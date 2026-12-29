package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"strconv"
	"strings"
	"sync"
)

const maxBody = 1 << 20

type Scenario struct {
	Version      int
	Model        string
	Steps        []Step
	Capabilities Capabilities
}
type Capabilities struct {
	Streaming  *bool
	Tools      *bool
	ImageInput *bool
}

func enabled(b *bool) bool { return b == nil || *b }
func (c Capabilities) snapshot() map[string]bool {
	return map[string]bool{"streaming": enabled(c.Streaming), "tools": enabled(c.Tools), "imageInput": enabled(c.ImageInput)}
}

type Step struct {
	Name  string
	Match map[string]json.RawMessage
	Reply Reply
}
type Reply struct {
	Text         []string
	Reasoning    []string
	Tools        []Tool
	Finish       string
	Usage        *Usage
	DelayMS      int
	ChunkDelayMS int
	Fault        string
	Status       int
	RetryAfter   int
}
type Tool struct {
	ID   string
	Name string
	Args []string
}
type Usage struct {
	Prompt     int
	Completion int
}

func loadScenario(filename string) (Scenario, error) {
	var s Scenario
	file, err := os.Open(filename)
	if err != nil {
		return s, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxBody+1))
	if err != nil {
		return s, err
	}
	if len(data) > maxBody {
		return s, errors.New("scenario exceeds 1 MiB")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&s); err != nil {
		return s, err
	}
	if d.Decode(new(any)) != io.EOF {
		return s, errors.New("unexpected trailing scenario data")
	}
	return s, s.validate()
}
func (s Scenario) validate() error {
	if s.Version != 1 || s.Model == "" || len(s.Model) > 128 || len(s.Steps) == 0 || len(s.Steps) > 1024 {
		return errors.New("version 1, nonempty model (max 128 bytes), and 1–1024 steps required")
	}
	names := map[string]bool{}
	for _, step := range s.Steps {
		if step.Name == "" || len(step.Name) > 128 || names[step.Name] || len(step.Match) == 0 {
			return errors.New("unique step names and nonempty match required")
		}
		names[step.Name] = true
		for p := range step.Match {
			if !strings.HasPrefix(p, "/") || len(p) > 1024 {
				return fmt.Errorf("invalid match pointer in step %q", step.Name)
			}
			for i := 0; i < len(p); i++ {
				if p[i] == '~' && (i+1 == len(p) || (p[i+1] != '0' && p[i+1] != '1')) {
					return fmt.Errorf("invalid escape in %q", p)
				}
			}
		}
		r := step.Reply
		if r.DelayMS < 0 || r.DelayMS > 30000 || r.ChunkDelayMS < 0 || r.ChunkDelayMS > 1000 {
			return fmt.Errorf("invalid delay in %q", step.Name)
		}
		if len(r.Text)+len(r.Reasoning)+len(r.Tools) > 128 {
			return fmt.Errorf("too many chunks in %q", step.Name)
		}
		if r.Status != 0 && (r.Status < 400 || r.Status > 599 || len(r.Text)+len(r.Reasoning)+len(r.Tools) > 0 || r.Fault != "" || r.Usage != nil || r.Finish != "") {
			return fmt.Errorf("HTTP error must be 400–599 and exclusive in %q", step.Name)
		}
		if r.RetryAfter < 0 || r.RetryAfter > 60 || (r.RetryAfter > 0 && r.Status == 0) {
			return fmt.Errorf("invalid RetryAfter in %q", step.Name)
		}
		if r.Fault != "" && r.Fault != "eof" && r.Fault != "hang" {
			return fmt.Errorf("invalid fault in %q", step.Name)
		}
		if r.Finish != "" && r.Finish != "stop" && r.Finish != "tool_calls" && r.Finish != "length" && r.Finish != "content_filter" {
			return fmt.Errorf("invalid finish in %q", step.Name)
		}
		if r.Usage != nil && (r.Usage.Prompt < 0 || r.Usage.Completion < 0 || r.Usage.Prompt > 10000000 || r.Usage.Completion > 10000000) {
			return fmt.Errorf("invalid usage in %q", step.Name)
		}
		if len(r.Tools) > 0 && !enabled(s.Capabilities.Tools) {
			return fmt.Errorf("tools disabled in step %q", step.Name)
		}
		if r.Fault != "" && !enabled(s.Capabilities.Streaming) {
			return fmt.Errorf("streaming disabled in step %q", step.Name)
		}
		ids := map[string]bool{}
		n := len(r.Text) + len(r.Reasoning)
		for _, tool := range r.Tools {
			n += 1 + len(tool.Args)
			var object map[string]any
			args := strings.Join(tool.Args, "")
			if tool.ID == "" || tool.Name == "" || ids[tool.ID] || json.Unmarshal([]byte(args), &object) != nil || object == nil {
				return fmt.Errorf("invalid or duplicate tool call in %q", step.Name)
			}
			ids[tool.ID] = true
		}
		if n > 128 {
			return fmt.Errorf("too many fragments in %q", step.Name)
		}
	}
	return nil
}

// RFC 6901 subset: JSON object keys and canonical non-negative array indices.
func pointer(root any, path string) (any, bool) {
	cur := root
	for _, token := range strings.Split(path[1:], "/") {
		token = strings.ReplaceAll(strings.ReplaceAll(token, "~1", "/"), "~0", "~")
		switch v := cur.(type) {
		case map[string]any:
			var ok bool
			cur, ok = v[token]
			if !ok {
				return nil, false
			}
		case []any:
			i, err := strconv.Atoi(token)
			if err != nil || i < 0 || i >= len(v) || strconv.Itoa(i) != token {
				return nil, false
			}
			cur = v[i]
		default:
			return nil, false
		}
	}
	return cur, true
}
func decode(data []byte) (any, error) {
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	var value any
	if err := d.Decode(&value); err != nil {
		return nil, err
	}
	if d.Decode(new(any)) != io.EOF {
		return nil, errors.New("trailing JSON")
	}
	return value, nil
}

type state struct {
	mu       sync.Mutex
	scenario Scenario
	next     int
	misses   int
}

func (s *state) take(req map[string]any, streaming bool) (Step, int, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.next
	if i >= len(s.scenario.Steps) || req["model"] != s.scenario.Model {
		s.noteMiss()
		return Step{}, i, false
	}
	step := s.scenario.Steps[i]
	if step.Reply.Fault != "" && !streaming {
		s.noteMiss()
		return Step{}, i, false
	}
	for p, want := range step.Match {
		actual, exists := pointer(req, p)
		expected, err := decode(want)
		if !exists || err != nil || !reflect.DeepEqual(actual, expected) {
			s.noteMiss()
			return Step{}, i, false
		}
	}
	s.next++
	return step, i, true
}
func (s *state) noteMiss() {
	if s.misses < 1000000000 {
		s.misses++
	}
}
func (s *state) snapshot() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return map[string]any{"consumed": s.next, "remaining": len(s.scenario.Steps) - s.next, "mismatches": s.misses}
}
