package main

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
)

const maxSamples = 15

// report collects counters and a few samples per issue for report.md/json.
type report struct {
	Counts  map[string]int      `json:"counts"`
	Samples map[string][]string `json:"samples"`
	Stats   map[string]any      `json:"stats"`
	Tags    map[string]int      `json:"html_tags"`
}

func newReport() *report {
	return &report{Counts: map[string]int{}, Samples: map[string][]string{}, Stats: map[string]any{}, Tags: map[string]int{}}
}

func (r *report) add(key, sample string) {
	r.Counts[key]++
	if s := r.Samples[key]; len(s) < maxSamples && !slices.Contains(s, sample) {
		r.Samples[key] = append(s, sample)
	}
}

// countTags records the HTML tag names used in s.
func (r *report) countTags(s string) {
	for {
		i := strings.IndexByte(s, '<')
		if i < 0 {
			return
		}
		s = s[i+1:]
		j := strings.IndexAny(s, " >/")
		if j == 0 && s[0] == '/' {
			continue // closing tag
		}
		if j > 0 && j < 20 {
			r.Tags[strings.ToLower(s[:j])]++
		}
	}
}

func (r *report) write(dir string) error {
	b, _ := json.MarshalIndent(r, "", "  ")
	if err := os.WriteFile(dir+"/report.json", b, 0o644); err != nil {
		return err
	}
	var md strings.Builder
	md.WriteString("# Build report\n\n## Stats\n\n")
	for _, k := range sortedKeys(r.Stats) {
		fmt.Fprintf(&md, "- **%s**: %v\n", k, r.Stats[k])
	}
	md.WriteString("\n## Issues\n\n| issue | count | samples |\n|---|---|---|\n")
	for _, k := range sortedKeys(r.Counts) {
		fmt.Fprintf(&md, "| %s | %d | %s |\n", k, r.Counts[k], strings.ReplaceAll(strings.Join(r.Samples[k], "; "), "|", "\\|"))
	}
	md.WriteString("\n## HTML tags\n\n")
	for _, k := range sortedKeys(r.Tags) {
		fmt.Fprintf(&md, "%s=%d ", k, r.Tags[k])
	}
	md.WriteString("\n")
	return os.WriteFile(dir+"/report.md", []byte(md.String()), 0o644)
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
