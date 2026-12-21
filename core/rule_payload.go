package core

import (
	"compress/flate"
	"encoding/json"
	"encoding/json/jsontext"
	"io"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"
)

// rulePayload is an immutable JSON array shared by store snapshots. Large
// inline providers can contain hundreds of thousands of strings. Keep only
// their compressed bytes between refreshes, including while the UI is closed.
type rulePayload struct {
	data string
	size int
}

func (p rulePayload) IsZero() bool { return p.size == 0 }

func (p *rulePayload) set(entries []string) error {
	if len(entries) == 0 {
		*p = rulePayload{}
		return nil
	}
	raw, err := json.Marshal(entries)
	if err != nil {
		return err
	}
	if len(raw) >= 4096 {
		var buf strings.Builder
		w, err := flate.NewWriter(&buf, flate.BestSpeed)
		if err != nil {
			return err
		}
		if _, err := w.Write(raw); err != nil {
			return err
		}
		if err := w.Close(); err != nil {
			return err
		}
		if buf.Len() < len(raw) {
			*p = rulePayload{data: buf.String(), size: len(raw)}
			return nil
		}
	}
	*p = rulePayload{data: string(raw), size: len(raw)}
	return nil
}

func (p *rulePayload) UnmarshalJSON(data []byte) error {
	var entries []string
	if err := json.Unmarshal(data, &entries); err != nil {
		return err
	}
	return p.set(entries)
}

func (p rulePayload) MarshalJSON() ([]byte, error) {
	if p.IsZero() {
		return []byte("[]"), nil
	}
	if p.size == len(p.data) {
		return []byte(p.data), nil
	}
	reader := flate.NewReader(strings.NewReader(p.data))
	defer reader.Close()
	raw := make([]byte, p.size)
	_, err := io.ReadFull(reader, raw)
	return raw, err
}

func (p *rulePayload) UnmarshalYAML(node *yaml.Node) error {
	var entries []string
	if err := node.Decode(&entries); err != nil {
		return err
	}
	return p.set(entries)
}

// Decode one string at a time. Rebuilding the entire []string here would
// allocate a second copy of each rule while rendering the YAML document.
func (p rulePayload) writeYAML(builder *strings.Builder) error {
	var src io.Reader = strings.NewReader(p.data)
	if p.size != len(p.data) {
		reader := flate.NewReader(src)
		defer reader.Close()
		src = reader
	}
	dec := jsontext.NewDecoder(src)
	if _, err := dec.ReadToken(); err != nil { // opening bracket
		return err
	}
	builder.WriteString("    payload:\n")
	var quoted []byte
	for {
		tok, err := dec.ReadToken()
		if err != nil {
			return err
		}
		if tok.Kind() == ']' {
			return nil
		}
		builder.WriteString("      - ")
		quoted = strconv.AppendQuote(quoted[:0], tok.String())
		builder.Write(quoted)
		builder.WriteByte('\n')
	}
}
