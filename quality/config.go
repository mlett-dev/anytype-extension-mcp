package quality

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"os"
)

// LoadConfig is strict: a misspelled rule must not silently disable checks.
// The optional file contains policy only; IDs/values are installation data.
func LoadConfig(path string) (Config, error) {
	if path == "" {
		return Config{}, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return Config{}, err
	}
	if len(b) > 1024*1024 {
		return Config{}, fmt.Errorf("quality config exceeds 1 MiB")
	}
	var c Config
	d := json.NewDecoder(bytes.NewReader(b))
	d.DisallowUnknownFields()
	if err = d.Decode(&c); err != nil {
		return c, err
	}
	if err = d.Decode(new(any)); err != io.EOF {
		return c, fmt.Errorf("quality config must be a single JSON document")
	}
	for _, space := range c.Spaces {
		for _, v := range space.Views {
			if v.ObjectID == "" || v.ViewID == "" || len(v.Expected) == 0 {
				return c, fmt.Errorf("view rules need object_id, view_id and expected settings")
			}
		}
		for _, p := range space.Types {
			for _, i := range p.Inherit {
				if i.Property == "" {
					return c, fmt.Errorf("inheritance property must not be empty")
				}
			}
			for _, d := range p.Defaults {
				if String(d["key"]) == "" || len(d) != 2 {
					return c, fmt.Errorf("defaults require key and one typed value")
				}
			}
		}
	}
	return c, nil
}

func (s *Session) validatePolicy(p Policy) error {
	check := func(k string) error {
		if _, ok := s.Props[k]; !ok {
			return fmt.Errorf("workspace policy references missing property %q", k)
		}
		return nil
	}
	keys := append(append([]string{}, p.Required...), p.DuplicateKeys...)
	for _, d := range p.Defaults {
		keys = append(keys, String(d["key"]))
	}
	for _, r := range p.Inherit {
		keys = append(keys, r.Property)
		if r.Source != "" {
			keys = append(keys, r.Source)
		}
		if r.Via != "" {
			keys = append(keys, r.Via)
			if def := s.Props[r.Via]; def != nil && field(String(def["format"])) != "objects" {
				return fmt.Errorf("inheritance via %q must be an object relation", r.Via)
			}
		}
	}
	for _, c := range p.Conditions {
		keys = append(keys, c.Property)
		keys = append(keys, c.Required...)
		for _, d := range c.Defaults {
			keys = append(keys, String(d["key"]))
		}
	}
	for _, k := range keys {
		if err := check(k); err != nil {
			return err
		}
	}
	return nil
}
