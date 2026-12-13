package main

import (
	"bufio"
	"encoding/json"
	"os"
)

// Usage sums one agent's model responses from its transcript.
type Usage struct {
	Input       int64          `json:"input"`
	Output      int64          `json:"output"`
	CacheWrite  int64          `json:"cache_write"`
	CacheRead   int64          `json:"cache_read"`
	Responses   int            `json:"responses"`
	PeakContext int64          `json:"peak_context"`          // largest prompt of one response: input+cache
	Tools       map[string]int `json:"tools,omitempty"`       // tool calls the model made
	Inner       map[string]int `json:"inner_tools,omitempty"` // tool calls made from inside REPL scripts
	Weighted    float64        `json:"weighted"`              // input-token equivalents, see weigh
	Found       bool           `json:"found"`
}

// weigh prices tokens like the API does relative to fresh input: cache
// writes 1.25x, cache reads 0.1x, output 5x. A rough stand-in for how much
// of the subscription a run uses.
func (u *Usage) weigh() {
	u.Weighted = float64(u.Input) + 1.25*float64(u.CacheWrite) + 0.1*float64(u.CacheRead) + 5*float64(u.Output)
}

func (u *Usage) add(o Usage) {
	u.Input += o.Input
	u.Output += o.Output
	u.CacheWrite += o.CacheWrite
	u.CacheRead += o.CacheRead
	u.Responses += o.Responses
	if o.PeakContext > u.PeakContext {
		u.PeakContext = o.PeakContext
	}
	if u.Tools == nil {
		u.Tools = map[string]int{}
	}
	for k, v := range o.Tools {
		u.Tools[k] += v
	}
	if u.Inner == nil {
		u.Inner = map[string]int{}
	}
	for k, v := range o.Inner {
		u.Inner[k] += v
	}
	u.Found = u.Found || o.Found
	u.weigh()
}

// readUsage parses a Claude Code transcript. Usage is repeated on every
// content-block line of a response, so it is counted once per message id.
func readUsage(path string) Usage {
	u := Usage{Tools: map[string]int{}, Inner: map[string]int{}}
	f, err := os.Open(path) //nolint:gosec // our own run's transcript
	if err != nil {
		return u
	}
	defer func() { _ = f.Close() }()
	u.Found = true
	seen := map[string]bool{}
	br := bufio.NewReaderSize(f, 1<<20)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			var e struct {
				Type    string `json:"type"`
				Message struct {
					ID      string `json:"id"`
					Model   string `json:"model"`
					Content []struct {
						Type string `json:"type"`
						Name string `json:"name"`
					} `json:"content"`
					Usage *struct {
						In  int64 `json:"input_tokens"`
						Out int64 `json:"output_tokens"`
						CW  int64 `json:"cache_creation_input_tokens"`
						CR  int64 `json:"cache_read_input_tokens"`
					} `json:"usage"`
				} `json:"message"`
			}
			if json.Unmarshal(line, &e) == nil && e.Type == "assistant" {
				m := e.Message
				// Calls made by a REPL script are logged as "<synthetic>" responses.
				synthetic := m.Model == "<synthetic>"
				for _, b := range m.Content {
					if b.Type == "tool_use" {
						if synthetic {
							u.Inner[b.Name]++
						} else {
							u.Tools[b.Name]++
						}
					}
				}
				if !synthetic && m.Usage != nil && (m.ID == "" || !seen[m.ID]) {
					seen[m.ID] = true
					u.Responses++
					u.Input += m.Usage.In
					u.Output += m.Usage.Out
					u.CacheWrite += m.Usage.CW
					u.CacheRead += m.Usage.CR
					if c := m.Usage.In + m.Usage.CW + m.Usage.CR; c > u.PeakContext {
						u.PeakContext = c
					}
				}
			}
		}
		if err != nil {
			break
		}
	}
	u.weigh()
	return u
}
