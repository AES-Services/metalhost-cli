package output

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"google.golang.org/protobuf/proto"
	"gopkg.in/yaml.v3"
)

// Write renders value to w in the requested format. API responses are protobuf
// messages, so json/yaml route through protojson to preserve proto semantics
// (enum names instead of integers, lowerCamelCase field names, oneofs,
// well-known types). Falling back to encoding/json or yaml.v3 directly would
// emit raw enum integers and mangled Go field names — diverging from the
// proto-JSON the dashboard and `vm apply` speak.
func Write(w io.Writer, format string, value any) error {
	write, err := writerFor(format)
	if err != nil {
		return err
	}
	return write(w, value)
}

// CheckFormat reports a format Write does not know, so a command can refuse it before it changes
// anything rather than after.
func CheckFormat(format string) error {
	_, err := writerFor(format)
	return err
}

func writerFor(format string) (func(io.Writer, any) error, error) {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "", "table":
		return renderTable, nil
	case "json":
		return writeJSON, nil
	case "yaml":
		return writeYAML, nil
	case "name", "quiet":
		return renderNames, nil
	default:
		return nil, fmt.Errorf("unknown output format %q: want table, json, yaml or name", format)
	}
}

func writeJSON(w io.Writer, value any) error {
	if msg, ok := value.(proto.Message); ok {
		b, err := protoJSON(msg)
		if err != nil {
			return err
		}
		var indented bytes.Buffer
		if err := json.Indent(&indented, b, "", "  "); err != nil {
			return err
		}
		indented.WriteByte('\n')
		_, err = w.Write(indented.Bytes())
		return err
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(value)
}

func writeYAML(w io.Writer, value any) error {
	enc := yaml.NewEncoder(w)
	enc.SetIndent(2)
	defer enc.Close()
	if msg, ok := value.(proto.Message); ok {
		// Marshal to proto-JSON first, then re-decode into a generic structure so
		// the YAML keeps proto field names and enum strings. yaml.v3 parses the
		// JSON bytes (JSON is valid YAML) into the intermediate value.
		b, err := protoJSON(msg)
		if err != nil {
			return err
		}
		var intermediate any
		if err := yaml.Unmarshal(b, &intermediate); err != nil {
			return err
		}
		return enc.Encode(intermediate)
	}
	return enc.Encode(value)
}
