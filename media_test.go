package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestTGReceive(t *testing.T) {
	t.Setenv("LITE_WORK", "")
	a := open(t.TempDir() + "/app")
	defer a.db.Close()
	a.cfg = testConfig(t, "https://model.invalid", "test")
	p := a.profile("local")
	p.Vision = true
	a.cfg.Models[p.Alias] = p
	b := binding{"tg", "bot", "42", "token", ""}
	seen := false
	a.http.Transport = wire(func(q *http.Request) string {
		switch {
		case strings.HasSuffix(q.URL.Path, "getUpdates"):
			return `{"ok":true,"result":[{"update_id":10,"message":{"from":{"id":42},"chat":{"type":"private","id":42},"caption":"看图","photo":[{"file_id":"privateid"}]}}]}`
		case strings.HasSuffix(q.URL.Path, "getFile"):
			return `{"ok":true,"result":{"file_path":"photos/a.jpg"}}`
		case strings.HasSuffix(q.URL.Path, "photos/a.jpg"):
			return "\xff\xd8\xfftest"
		case q.URL.Host == "model.invalid":
			d, _ := io.ReadAll(q.Body)
			s := string(d)
			seen = strings.Contains(s, "data:image/jpeg;base64,") && strings.Contains(s, "看图") && !strings.Contains(s, "privateid")
			return `{"choices":[{"message":{"content":"ok"}}]}`
		case strings.HasSuffix(q.URL.Path, "sendMessage"):
			return `{"ok":true,"result":{"message_id":9}}`
		}
		panic(q.URL.Path)
	})
	l, c, e := a.poll(b, "")
	must(e)
	a.accept(b, l, c)
	a.accept(b, l, c)
	a.drain(b)
	fs, _ := os.ReadDir(a.workDir())
	if !seen || len(fs) != 1 {
		t.Fatal(fmt.Sprint("vision or attachment missing ", seen, fs))
	}
	check(t, a.num("select count(*) from turns where body like '%base64%'") == 0)
}
func TestTGSend(t *testing.T) {
	t.Setenv("LITE_WORK", "")
	a := fixture(t)
	b := binding{"tg", "bot", "42", "token", ""}
	save(a.workDir()+"/out", []byte("example"))
	j, ok := a.start(b.route(), 0)
	check(t, ok)
	defer j.finish()
	a.accept(b, []event{{ID: "1", From: "42", Text: "send"}}, "2")
	j.event = 1
	j.channel = b
	for kind, method := range map[string]string{"image": "Photo", "video": "Video", "voice": "Voice", "file": "Document"} {
		sent := false
		a.http.Transport = wire(func(q *http.Request) string {
			if !strings.HasSuffix(q.URL.Path, "send"+method) {
				t.Fatal(q.URL.Path)
			}
			f, _, err := q.FormFile(strings.ToLower(method))
			must(err)
			defer f.Close()
			data, _ := io.ReadAll(f)
			sent = string(data) == "example" && q.FormValue("chat_id") == "42"
			return `{"ok":true,"result":{"message_id":9}}`
		})
		var c call
		c.Function.Name = "send_media"
		c.Function.Arguments = fmt.Sprintf(`{"path":"out","kind":"%s"}`, kind)
		v, e := j.tool(c, "")
		if !sent || e != nil {
			t.Fatal(v, e)
		}
	}
}
