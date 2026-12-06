// Interposed through DYLD_INSERT_LIBRARIES so file I/O is observed without sudo.
#include <fcntl.h>
#include <stdarg.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/types.h>
#include <unistd.h>

static int trace_fd = -1;

__attribute__((constructor)) static void trace_init(void) {
	const char *path = getenv("SM_IO_TRACE");
	if (path != NULL && *path != '\0') {
		trace_fd = open(path, O_WRONLY | O_CREAT | O_APPEND | O_CLOEXEC, 0600);
	}
}

static void emit(const char *format, ...) {
	if (trace_fd < 0) {
		return;
	}
	char line[4352];
	va_list args;
	va_start(args, format);
	int n = vsnprintf(line, sizeof line, format, args);
	va_end(args);
	if (n > 0) {
		write(trace_fd, line, n < (int)sizeof line ? (size_t)n : sizeof line - 1);
	}
}

static int traced_open(const char *path, int flags, ...) {
	mode_t mode = 0;
	if (flags & O_CREAT) {
		va_list args;
		va_start(args, flags);
		mode = (mode_t)va_arg(args, int);
		va_end(args);
	}
	int fd = open(path, flags, mode);
	if (fd >= 0) {
		emit("O %d %s\n", fd, path);
	}
	return fd;
}

static int traced_openat(int dir, const char *path, int flags, ...) {
	mode_t mode = 0;
	if (flags & O_CREAT) {
		va_list args;
		va_start(args, flags);
		mode = (mode_t)va_arg(args, int);
		va_end(args);
	}
	int fd = openat(dir, path, flags, mode);
	if (fd >= 0) {
		emit("A %d %d %s\n", fd, dir, path);
	}
	return fd;
}

static ssize_t traced_read(int fd, void *buffer, size_t size) {
	ssize_t n = read(fd, buffer, size);
	if (n > 0) {
		off_t end = lseek(fd, 0, SEEK_CUR);
		if (end >= 0) {
			emit("R %d %lld %zd\n", fd, (long long)(end - n), n);
		}
	}
	return n;
}

static ssize_t traced_pread(int fd, void *buffer, size_t size, off_t offset) {
	ssize_t n = pread(fd, buffer, size, offset);
	if (n > 0) {
		emit("R %d %lld %zd\n", fd, (long long)offset, n);
	}
	return n;
}

static int traced_close(int fd) {
	if (fd != trace_fd) {
		emit("C %d\n", fd);
	}
	return close(fd);
}

#define INTERPOSE(replacement, original) \
	__attribute__((used)) static struct { const void *r; const void *o; } interpose_##original \
	__attribute__((section("__DATA,__interpose"))) = {(const void *)replacement, (const void *)original}

INTERPOSE(traced_open, open);
INTERPOSE(traced_openat, openat);
INTERPOSE(traced_read, read);
INTERPOSE(traced_pread, pread);
INTERPOSE(traced_close, close);
