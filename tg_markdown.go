package main

import (
	"fmt"
	"net/url"
	"sort"
	"strings"
	"unicode/utf16"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
)

// Telegram indexes ranges in UTF-16, not bytes or Go runes. Keep the original
// Markdown in SQLite; only transform final chat text at the transport boundary.
type tgEntity struct {
	Type     string `json:"type"`
	Offset   int    `json:"offset"`
	Length   int    `json:"length"`
	URL      string `json:"url,omitempty"`
	Language string `json:"language,omitempty"`
}
type tgText struct {
	body  string
	spans []tgEntity
}
type mdWriter struct {
	strings.Builder
	src   []byte
	units int
	spans []tgEntity
}

func (w *mdWriter) write(s string) {
	w.WriteString(s)
	for _, r := range s {
		w.units += utf16.RuneLen(r)
	}
}
func (w *mdWriter) render(n ast.Node, depth int) {
	// Bound recursion on deeply nested model output.
	if depth > 80 {
		panic(mdDepth{})
	}
	e := tgEntity{Offset: w.units}
	var suffix string
	switch v := n.(type) {
	case *ast.Text:
		w.write(string(v.Value(w.src)))
		if v.SoftLineBreak() || v.HardLineBreak() {
			w.write("\n")
		}
	case *ast.String:
		w.write(string(v.Value))
	case *ast.RawHTML:
		w.write(string(v.Segments.Value(w.src)))
	case *ast.HTMLBlock:
		w.write(string(v.Text(w.src)))
	case *ast.AutoLink:
		w.write(string(v.Label(w.src)))
	case *ast.ThematicBreak:
		w.write("———")
	case *ast.Heading:
		e.Type = "bold"
	case *ast.Emphasis:
		e.Type = "italic"
		if v.Level == 2 {
			e.Type = "bold"
		}
	case *ast.Blockquote:
		e.Type = "blockquote"
	case *ast.CodeSpan:
		e.Type = "code"
	case *ast.CodeBlock:
		e.Type = "pre"
		w.write(strings.TrimSuffix(string(v.Lines().Value(w.src)), "\n"))
	case *ast.FencedCodeBlock:
		e.Type = "pre"
		e.Language = cut(string(v.Language(w.src)), 32)
		w.write(strings.TrimSuffix(string(v.Lines().Value(w.src)), "\n"))
	case *ast.Link:
		dest := string(v.Destination)
		u, err := url.Parse(dest)
		if err == nil && u.Host != "" && u.User == nil && (u.Scheme == "https" || u.Scheme == "http") && len(dest) <= 2048 {
			e.Type = "text_link"
			e.URL = dest
		} else {
			suffix = " (" + dest + ")"
		}
	case *ast.Image:
		suffix = " (" + string(v.Destination) + ")"
	}
	i := 0
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		if i > 0 && c.Type() == ast.TypeBlock {
			w.write("\n")
			if c.HasBlankPreviousLines() {
				w.write("\n")
			}
		}
		if list, ok := n.(*ast.List); ok {
			if list.IsOrdered() {
				w.write(fmt.Sprintf("%d. ", list.Start+i))
			} else {
				w.write("• ")
			}
		}
		w.render(c, depth+1)
		i++
	}
	w.write(suffix)
	e.Length = w.units - e.Offset
	if e.Type != "" && e.Length > 0 {
		w.spans = append(w.spans, e)
	}
}

type mdDepth struct{}

func markdown(s string) (out tgText) {
	out.body = s
	if len(s) > 1<<20 || !strings.ContainsAny(s, "*`_~#>[\n") {
		return
	}
	defer func() {
		if r := recover(); r != nil {
			if _, ok := r.(mdDepth); !ok {
				panic(r)
			}
		}
	}()
	w := mdWriter{src: []byte(s)}
	doc := goldmark.DefaultParser().Parse(text.NewReader(w.src))
	w.render(doc, 0)
	if len(w.spans) == 0 || strings.TrimSpace(w.String()) == "" {
		return
	}
	sort.SliceStable(w.spans, func(i, j int) bool {
		a, b := w.spans[i], w.spans[j]
		if a.Offset == b.Offset {
			return a.Length > b.Length
		}
		return a.Offset < b.Offset
	})
	return tgText{w.String(), w.spans}
}

// Split after formatting so a fenced block can span multiple messages.
func (t tgText) parts() []tgText {
	var parts []tgText
	start, base, pos, index := 0, 0, 0, 0
	flush := func(end int) {
		if end == start {
			return
		}
		p := tgText{body: t.body[start:end]}
		for index < len(t.spans) && t.spans[index].Offset+t.spans[index].Length <= base {
			index++
		}
		for _, e := range t.spans[index:] {
			if e.Offset >= pos {
				break
			}
			lo, hi := max(base, e.Offset), min(pos, e.Offset+e.Length)
			if hi <= lo {
				continue
			}
			e.Offset, e.Length = lo-base, hi-lo
			p.spans = append(p.spans, e)
		}
		if strings.TrimSpace(p.body) != "" {
			parts = append(parts, p)
		}
		start, base = end, pos
	}
	for i, r := range t.body {
		n := utf16.RuneLen(r)
		if pos-base+n > 3600 {
			flush(i)
		}
		pos += n
	}
	flush(len(t.body))
	return parts
}
