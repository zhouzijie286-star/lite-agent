package main

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
)

func TestCaptionReturn(t *testing.T) {
	for _, kind := range []string{"tg", "wx"} {
		for _, cancel := range []bool{false, true} {
			t.Run(fmt.Sprint(kind, cancel), func(t *testing.T) {
				t.Setenv("LITE_WORK", "")
				a := fixture(t)
				b := binding{kind, "bot", "42", "fake", "https://ilinkai.weixin.qq.com"}
				v := event{ID: "7", From: b.Owner, Text: "return this file", Media: []attachment{{Kind: "file", ID: "ref", Name: "in.bin"}}}
				if kind == "wx" {
					v.Handle = "ctx"
				}
				must(a.accept(b, []event{v}, "8"))
				uploads, calls, wxSent := 0, 0, 0
				a.http.Transport = wxWire(func(q *http.Request) string {
					p := q.URL.Path
					switch {
					case strings.HasSuffix(p, "/getFile"):
						return `{"ok":true,"result":{"file_path":"files/test.bin"}}`
					case strings.HasSuffix(p, "/files/test.bin"), strings.HasSuffix(p, "/download"):
						return "body"
					case q.URL.Host == "model.invalid":
						calls++
						if calls <= 2 {
							files, e := os.ReadDir(a.workDir())
							must(e)
							check(t, len(files) == 1)
							if cancel {
								a.task(b.route(), "/stop")
							}
							return toolResponse("send_media", string(encode(obj{"kind": "file", "path": files[0].Name()})))
						}
						return `{"choices":[{"message":{"content":"ok"}}]}`
					case strings.HasSuffix(p, "/getuploadurl"):
						return `{"ret":0,"upload_param":"test"}`
					case strings.HasSuffix(p, "/upload"), strings.HasSuffix(p, "/sendDocument"):
						uploads++
					case strings.HasSuffix(p, "/sendmessage"):
						raw, _ := io.ReadAll(q.Body)
						if strings.Contains(string(raw), `"file_item"`) {
							wxSent++
						}
						return `{"ret":0}`
					case strings.HasSuffix(p, "/sendMessage"), strings.HasSuffix(p, "/sendChatAction"):
					default:
						t.Fatal("unexpected request")
					}
					return `{"ok":true,"result":{"message_id":9}}`
				})
				a.drain(b)
				if cancel {
					check(t, calls == 1 && uploads == 0 && wxSent == 0)
					return
				}
				if uploads != 1 || calls != 3 || kind == "wx" && wxSent != 1 {
					t.Fatalf("uploads=%d calls=%d wxSent=%d", uploads, calls, wxSent)
				}
			})
		}
	}
}
