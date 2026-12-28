package main

import (
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
)

// Exercise the real event queue, attachment download, receipt and follow-up upload.
func TestTGUncaptioned(t *testing.T) {
	for _, tc := range []struct{ field, kind, method, raw, sample string }{
		{"photo", "image", "Photo", "\xff\xd8\xffimage", "LITE_SAMPLE_JPG"},
		{"document", "file", "Document", "普通文档正文", ""},
		{"video", "video", "Video", "video data", "LITE_SAMPLE_MP4"},
		{"voice", "voice", "Voice", "OggSvoice", "LITE_SAMPLE_OGG"},
		{"video_note", "video", "Video", "circle", ""},
		{"audio", "voice", "Voice", "audio", ""},
		{"animation", "video", "Video", "animated", ""},
		{"sticker", "file", "Document", "sticker", ""},
	} {
		t.Run(tc.field, func(t *testing.T) {
			t.Setenv("LITE_WORK", "")
			a := fixture(t)
			b := binding{"tg", "bot", "42", "token", ""}
			data := tc.raw
			if name := os.Getenv(tc.sample); name != "" {
				d, err := os.ReadFile(name)
				must(err)
				data = string(d)
			}
			field := obj{"file_id": "private-ref", "file_size": len(data), "file_name": "data.bin"}
			m := obj{"from": obj{"id": 42}, "chat": obj{"type": "private", "id": 42}, tc.field: field}
			if tc.field == "photo" {
				m[tc.field] = []obj{field}
			}
			var replies []string
			var saved string
			calls, uploads := 0, 0
			a.http.Transport = wire(func(q *http.Request) string {
				switch {
				case strings.HasSuffix(q.URL.Path, "/getUpdates"):
					return string(encode(obj{"ok": true, "result": []obj{{"update_id": 10, "message": m}}}))
				case strings.HasSuffix(q.URL.Path, "/getFile"):
					return `{"ok":true,"result":{"file_path":"files/test.bin"}}`
				case strings.HasSuffix(q.URL.Path, "/files/test.bin"):
					return data
				case strings.HasSuffix(q.URL.Path, "/sendMessage"):
					var v struct{ Text string }
					must(json.NewDecoder(q.Body).Decode(&v))
					replies = append(replies, v.Text)
				case q.URL.Host == "model.invalid":
					calls++
					if saved == "" {
						t.Fatal("captionless unsupported input sent to text model")
					}
					payload, err := io.ReadAll(q.Body)
					must(err)
					check(t, strings.Contains(string(payload), saved) && !strings.Contains(string(payload), "private-ref"))
					if calls == 1 {
						return toolResponse("send_media", string(encode(obj{"path": saved, "kind": tc.kind})))
					}
					return `{"choices":[{"message":{"content":"ok"}}]}`
				case strings.HasSuffix(q.URL.Path, "/send"+tc.method):
					f, _, err := q.FormFile(strings.ToLower(tc.method))
					must(err)
					defer f.Close()
					got, err := io.ReadAll(f)
					must(err)
					check(t, string(got) == data && q.FormValue("chat_id") == "42")
					uploads++
				default:
					t.Fatal("unexpected request")
				}
				return `{"ok":true,"result":{"message_id":9}}`
			})
			list, c, err := a.poll(b, "")
			must(err)
			a.accept(b, list, c)
			a.accept(b, list, c)
			a.drain(b)
			entries, err := os.ReadDir(a.workDir())
			must(err)
			if len(entries) != 1 || len(replies) != 1 || !strings.Contains(replies[0], "已保存") {
				t.Fatalf("missing receipt: %v", replies)
			}
			saved = entries[0].Name()
			check(t, read(a.workDir()+"/"+saved) == data)
			a.accept(b, []event{{ID: "11", From: "42", Text: "原样发回刚才的附件"}}, "12")
			a.drain(b)
			check(t, uploads == 1 && calls == 2 && len(replies) == 2 && replies[1] == "ok")
		})
	}
}
func TestWXUncaptioned(t *testing.T) {
	t.Setenv("LITE_WORK", "")
	for _, kind := range []string{"image", "video", "voice", "file"} {
		t.Run(kind, func(t *testing.T) {
			a := fixture(t)
			b := binding{"wx", "bot", "owner", "token", "https://ilinkai.weixin.qq.com"}
			a.accept(b, []event{{ID: "1", From: b.Owner, Handle: "testctx", Media: []attachment{{Kind: kind, ID: "private-id", Name: "in.bin"}}}}, "2")
			a.http.Transport = wire(func(q *http.Request) string {
				if strings.HasSuffix(q.URL.Path, "/download") {
					return "raw"
				}
				if strings.HasSuffix(q.URL.Path, "/sendmessage") {
					payload, err := io.ReadAll(q.Body)
					must(err)
					check(t, strings.Contains(string(payload), "已保存") && !strings.Contains(string(payload), "private-id"))
					return `{"ret":0}`
				}
				t.Fatal("unexpected request")
				return ""
			})
			a.drain(b)
			check(t, a.num("select count(*) from events where state='sent'") == 1)
		})
	}
}

func TestNoCaptionVision(t *testing.T) {
	t.Setenv("LITE_WORK", "")
	a := fixture(t)
	b := binding{"tg", "bot", "42", "token", ""}
	p := a.profile(b.route())
	p.Vision = true
	a.cfg.Models[p.Alias] = p
	a.accept(b, []event{{ID: "1", From: b.Owner, Media: []attachment{{Kind: "image", ID: "private"}}}}, "2")
	called := false
	a.http.Transport = wire(func(q *http.Request) string {
		switch {
		case strings.HasSuffix(q.URL.Path, "/getFile"):
			return `{"ok":true,"result":{"file_path":"photos/a.jpg"}}`
		case strings.HasSuffix(q.URL.Path, "/photos/a.jpg"):
			return "\xff\xd8\xffimage"
		case q.URL.Host == "model.invalid":
			payload, err := io.ReadAll(q.Body)
			must(err)
			called = strings.Contains(string(payload), "data:image/jpeg;base64,")
			return `{"choices":[{"message":{"content":"ok"}}]}`
		case strings.HasSuffix(q.URL.Path, "/sendMessage"):
			return `{"ok":true,"result":{"message_id":3}}`
		}
		t.Fatal("unexpected request")
		return ""
	})
	a.drain(b)
	check(t, called && a.num("select count(*) from turns where body like '%base64%'") == 0)
}

func TestAttachmentErrors(t *testing.T) {
	for _, mode := range []string{"unknown", "oversize", "missing"} {
		t.Run(mode, func(t *testing.T) {
			a := fixture(t)
			b := binding{"tg", "bot", "42", "token", ""}
			v := event{ID: "7", From: b.Owner}
			if mode == "oversize" {
				v.Media = []attachment{{Kind: "file", ID: "private", Size: mediaMax + 1}}
			}
			a.accept(b, []event{v}, "8")
			if mode == "missing" {
				a.exec("update events set input='[收到附件] ',handle='lost' where id=1")
			}
			a.http.Transport = wire(func(q *http.Request) string {
				if strings.HasSuffix(q.URL.Path, "/sendMessage") {
					return `{"ok":true,"result":{"message_id":9}}`
				}
				t.Fatal("unexpected request")
				return ""
			})
			a.drain(b)
			check(t, a.num("select count(*) from events where state='sent' and answer!='请发送文字。' and answer like '%附件%'") == 1)
		})
	}
}
