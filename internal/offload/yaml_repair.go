package offload

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/xhcz/sessionman/internal/sessions"
	"gopkg.in/yaml.v3"
)

func encodeHistoryYAML(history sessions.Session) ([]byte, error) {
	var buf bytes.Buffer
	encoder := yaml.NewEncoder(&buf)
	encoder.SetIndent(2)
	if err := encoder.Encode(history); err != nil {
		_ = encoder.Close()
		return nil, err
	}
	if err := encoder.Close(); err != nil {
		return nil, err
	}
	return RepairYAMLBlockScalarTabs(buf.Bytes()), nil
}

func unmarshalHistory(data []byte, out *sessions.Session) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		return json.Unmarshal(trimmed, out)
	}
	if err := yaml.Unmarshal(trimmed, out); err != nil {
		if repaired := RepairYAMLBlockScalarTabs(trimmed); !bytes.Equal(repaired, trimmed) {
			return yaml.Unmarshal(repaired, out)
		}
		return err
	}
	return nil
}

// RepairYAMLBlockScalarTabs works around a gopkg.in/yaml.v3 encoder bug where
// multiline strings starting with '\t' are emitted as "|" / "|-" / "|+" without
// an explicit indentation indicator (e.g. "|2-"), causing yaml.v3's parser to
// reject the leading tab on re-read.
func RepairYAMLBlockScalarTabs(data []byte) []byte {
	if !bytes.Contains(data, []byte{'\t'}) {
		return data
	}
	var lines [][]byte
	current := data
	for {
		var probe yaml.Node
		err := yaml.Unmarshal(current, &probe)
		if err == nil {
			return current
		}
		lineNum, ok := blockScalarTabErrorLine(err)
		if !ok {
			return data
		}
		if lines == nil {
			lines = bytes.Split(data, []byte{'\n'})
		}
		idx := lineNum - 1
		if idx < 0 || idx >= len(lines) {
			return data
		}
		updated, changed := addBlockScalarIndentIndicator(lines[idx], '2')
		if !changed {
			return data
		}
		lines[idx] = updated
		current = bytes.Join(lines, []byte{'\n'})
	}
}

func blockScalarTabErrorLine(err error) (int, bool) {
	const prefix = "yaml: line "
	const suffix = ": found a tab character where an indentation space is expected"
	msg := err.Error()
	if !strings.HasPrefix(msg, prefix) || !strings.HasSuffix(msg, suffix) {
		return 0, false
	}
	rest := strings.TrimSuffix(strings.TrimPrefix(msg, prefix), suffix)
	line, convErr := strconv.Atoi(rest)
	if convErr != nil || line <= 0 {
		return 0, false
	}
	return line, true
}

func addBlockScalarIndentIndicator(line []byte, indent byte) ([]byte, bool) {
	trimmed := bytes.TrimSuffix(line, []byte{'\r'})
	cr := len(trimmed) < len(line)
	n := len(trimmed)
	if n == 0 {
		return line, false
	}
	chomp := byte(0)
	if trimmed[n-1] == '-' || trimmed[n-1] == '+' {
		chomp = trimmed[n-1]
		n--
	}
	if n == 0 || (trimmed[n-1] != '|' && trimmed[n-1] != '>') {
		return line, false
	}
	out := make([]byte, 0, len(line)+1)
	out = append(out, trimmed[:n]...)
	out = append(out, indent)
	if chomp != 0 {
		out = append(out, chomp)
	}
	if cr {
		out = append(out, '\r')
	}
	return out, true
}
