//go:build windows

package fslink

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"

	"golang.org/x/sys/windows"
)

// IsLink accepts ModeIrregular because Go reports junctions that way.
func IsLink(mode os.FileMode) bool {
	return mode&(os.ModeSymlink|os.ModeIrregular) != 0
}

func sameTarget(existing, target string) bool {
	return strings.EqualFold(filepath.Clean(existing), filepath.Clean(target))
}

func sameHardlink(link, target string) (bool, error) {
	linkInfo, err := os.Stat(link)
	if err != nil {
		return false, fmt.Errorf("inspect link %s: %w", link, err)
	}
	if !linkInfo.Mode().IsRegular() {
		return false, nil
	}
	targetInfo, err := os.Stat(target)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("inspect link target %s: %w", target, err)
	}
	return os.SameFile(linkInfo, targetInfo), nil
}

// Create links a directory with a junction and a file with a hardlink.
func Create(target, link string) error {
	if !filepath.IsAbs(target) {
		return fmt.Errorf("create link %s -> %s: target must be absolute", link, target)
	}
	info, err := os.Stat(target)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("create link %s -> %s: %w", link, target, ErrTargetMissing)
	}
	if err != nil {
		return fmt.Errorf("create link %s -> %s: %w", link, target, err)
	}
	if info.IsDir() {
		return createJunction(target, link)
	}
	if err := os.Link(target, link); err != nil {
		return fmt.Errorf("create hardlink %s -> %s (both must be on one volume): %w", link, target, err)
	}
	return nil
}

// Replace points link at target; Windows cannot rename over a junction, so
// the old link is removed first and callers own rollback.
func Replace(target, link string) error {
	state, err := Inspect(link)
	if err != nil {
		return err
	}
	if state.Kind == Real {
		return fmt.Errorf("replace link %s: path exists and is not a link", link)
	}
	if state.Kind == Link {
		if err := os.Remove(link); err != nil {
			return fmt.Errorf("replace link %s: %w", link, err)
		}
	}
	return Create(target, link)
}

func createJunction(target, link string) error {
	if err := os.Mkdir(link, 0o755); err != nil {
		return fmt.Errorf("create junction %s -> %s: %w", link, target, err)
	}
	if err := setMountPoint(target, link); err != nil {
		_ = os.Remove(link)
		return fmt.Errorf("create junction %s -> %s: %w", link, target, err)
	}
	return nil
}

func setMountPoint(target, link string) error {
	path, err := windows.UTF16PtrFromString(link)
	if err != nil {
		return err
	}
	handle, err := windows.CreateFile(path, windows.GENERIC_WRITE, 0, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
	if err != nil {
		return fmt.Errorf("open %s: %w", link, err)
	}
	defer windows.CloseHandle(handle)
	buffer := mountPointBuffer(target)
	var returned uint32
	if err := windows.DeviceIoControl(handle, windows.FSCTL_SET_REPARSE_POINT, &buffer[0], uint32(len(buffer)), nil, 0, &returned, nil); err != nil {
		return fmt.Errorf("FSCTL_SET_REPARSE_POINT %s: %w", link, err)
	}
	return nil
}

// mountPointBuffer encodes REPARSE_DATA_BUFFER for IO_REPARSE_TAG_MOUNT_POINT.
func mountPointBuffer(target string) []byte {
	substitute := utf16.Encode([]rune(`\??\` + target))
	display := utf16.Encode([]rune(target))
	names := make([]uint16, 0, len(substitute)+len(display)+2)
	names = append(names, substitute...)
	names = append(names, 0)
	names = append(names, display...)
	names = append(names, 0)
	const header = 8
	buffer := make([]byte, 8+header+2*len(names))
	binary.LittleEndian.PutUint32(buffer[0:], windows.IO_REPARSE_TAG_MOUNT_POINT)
	binary.LittleEndian.PutUint16(buffer[4:], uint16(header+2*len(names)))
	binary.LittleEndian.PutUint16(buffer[8:], 0)
	binary.LittleEndian.PutUint16(buffer[10:], uint16(2*len(substitute)))
	binary.LittleEndian.PutUint16(buffer[12:], uint16(2*len(substitute)+2))
	binary.LittleEndian.PutUint16(buffer[14:], uint16(2*len(display)))
	for i, unit := range names {
		binary.LittleEndian.PutUint16(buffer[16+2*i:], unit)
	}
	return buffer
}
