package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"time"
)

type fragment struct {
	Index    int    `json:"index"`
	ID       string `json:"id"`
	Type     string `json:"type"`
	Function struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

func (j *run) stream(r io.Reader, c *completion, show bool) error {
	scan := bufio.NewScanner(r)
	scan.Buffer(make([]byte, 4096), 8<<20)
	var text, reason strings.Builder
	var calls []fragment
	last := time.Now()
	var finish string
	for scan.Scan() {
		if j.ctx.Err() != nil {
			return j.ctx.Err()
		}
		s, ok := strings.CutPrefix(scan.Text(), "data:")
		if !ok {
			continue
		}
		s = strings.TrimSpace(s)
		if s == "[DONE]" {
			var raw json.RawMessage
			if len(calls) > 0 {
				raw = encode(calls)
			}
			c.Choices = append(c.Choices, choice{Message: msg{Content: text.String(), Reason: reason.String(), Calls: raw}, Finish: finish})
			return nil
		}
		var v struct {
			Choices []struct {
				Delta  msg
				Finish string `json:"finish_reason"`
			}
			Usage usage
		}
		if e := json.Unmarshal([]byte(s), &v); e != nil {
			return e
		}
		if _, _, ok := v.Usage.known(); ok {
			c.Usage = v.Usage
		}
		if len(v.Choices) == 0 {
			continue
		}
		x := v.Choices[0]
		if x.Finish != "" {
			finish = x.Finish
		}
		text.WriteString(x.Delta.Content)
		reason.WriteString(x.Delta.Reason)
		if show && j.notify != nil && text.Len() > 0 && time.Since(last) > 3*time.Second {
			j.notify("生成中 · " + cut(text.String(), 800))
			last = time.Now()
		}
		if len(x.Delta.Calls) > 0 {
			var list []fragment
			if e := json.Unmarshal(x.Delta.Calls, &list); e != nil {
				return e
			}
			for _, d := range list {
				if d.Index < 0 || d.Index > len(calls) {
					return fmt.Errorf("工具序号无效")
				}
				if d.Index == len(calls) {
					calls = append(calls, d)
					continue
				}
				p := &calls[d.Index]
				p.Function.Name += d.Function.Name
				p.Function.Arguments += d.Function.Arguments
			}
		}
	}
	return io.ErrUnexpectedEOF
}
