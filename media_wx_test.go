package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
)

type wxWire func(*http.Request) string

func (w wxWire) RoundTrip(q *http.Request) (*http.Response, error) {
	r, e := wire(w).RoundTrip(q)
	r.Header = http.Header{"X-Encrypted-Param": []string{"secretparam"}}
	return r, e
}
func TestWXMedia(t *testing.T) {
	t.Setenv("LITE_WORK", "")
	for kind, n := range map[string]int{"image": 2, "voice": 3, "file": 4, "video": 5} {
		t.Run(kind, func(t *testing.T) {
			a := fixture(t)
			b := binding{"wx", "bot", "owner", "token", "https://ilinkai.weixin.qq.com"}
			var ciphertext, item string
			raw := "\x02#!SILK_V3test"
			save(a.workDir()+"/out.silk", []byte(raw))
			a.accept(b, []event{{ID: "1", From: b.Owner, Text: "test", Handle: "secretctx"}}, "2")
			j, ok := a.start(b.route(), 1)
			check(t, ok)
			defer j.cancel()
			j.channel = b
			a.http.Transport = wxWire(func(q *http.Request) string {
				var data []byte
				if q.Body != nil {
					data, _ = io.ReadAll(q.Body)
				}
				switch {
				case strings.HasSuffix(q.URL.Path, "getuploadurl"):
					return `{"ret":0,"upload_param":"ticket"}`
				case strings.HasSuffix(q.URL.Path, "/upload"):
					check(t, q.Header.Get("Authorization") == "" && q.Method == "POST" && len(data) == 16)
					ciphertext = string(data)
					return ""
				case strings.HasSuffix(q.URL.Path, "sendmessage"):
					var v struct {
						Msg struct {
							Item_list     []json.RawMessage
							Context_token string
						}
					}
					must(json.Unmarshal(data, &v))
					check(t, v.Msg.Context_token == "secretctx")
					item = string(v.Msg.Item_list[0])
					return `{"ret":0}`
				case strings.HasSuffix(q.URL.Path, "getupdates"):
					return fmt.Sprintf(`{"ret":0,"msgs":[{"message_id":2,"from_user_id":"owner","message_type":1,"context_token":"hidden","item_list":[%s,{"type":1,"text_item":{"text":"caption"}}]}]}`, item)
				case strings.HasSuffix(q.URL.Path, "/download"):
					check(t, q.URL.Query().Get("encrypted_query_param") == "secretparam")
					return ciphertext
				case q.URL.Host == "model.invalid":
					check(t, strings.Contains(string(data), "caption") && !strings.Contains(string(data), "secretparam"))
					return `{"choices":[{"message":{"content":"ok"}}]}`
				}
				panic(q.URL.Path)
			})
			var c call
			c.Function.Name = "send_media"
			c.Function.Arguments = fmt.Sprintf(`{"kind":"%s","path":"out.silk"}`, kind)
			v, e := j.tool(c, "")
			if e != nil || !strings.Contains(item, fmt.Sprintf(`"type":%d`, n)) {
				t.Fatal(v, e, item)
			}
			l, _, err := a.poll(b, "")
			must(err)
			check(t, len(l) == 1 && len(l[0].Media) == 1)
			a.accept(b, l, "3")
			j.finish()
			a.exec("update events set state='sent' where id=1")
			a.http.Transport = wrapText{a.http.Transport}
			a.drain(b)
			files, _ := os.ReadDir(a.workDir())
			check(t, len(files) == 2 && read(a.workDir()+"/"+files[0].Name()) == raw)
		})
	}
}

type wrapText struct{ http.RoundTripper }

func (w wrapText) RoundTrip(q *http.Request) (*http.Response, error) {
	if strings.HasSuffix(q.URL.Path, "sendmessage") {
		return wire(func(*http.Request) string { return `{"ret":0}` }).RoundTrip(q)
	}
	return w.RoundTripper.RoundTrip(q)
}
