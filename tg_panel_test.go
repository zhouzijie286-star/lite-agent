package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf16"
)

type panelTest struct {
	t       *testing.T
	a       *app
	b       binding
	seq     int
	updates string
	mu      sync.Mutex
	calls   []obj
}

func newPanelTest(t *testing.T) *panelTest {
	w := &panelTest{t: t, a: fixture(t), b: binding{"tg", "bot", "42", "fake", ""}}
	w.a.http.Transport = wire(func(r *http.Request) string {
		if r.URL.Host != "api.telegram.org" {
			t.Fatalf("unexpected: %s", r.URL.Host)
		}
		switch r.URL.Path {
		case "/botfake/getUpdates":
			return w.updates
		case "/botfake/answerCallbackQuery":
			return `{"ok":true}`
		case "/botfake/editMessageText", "/botfake/sendMessage":
			var p obj
			must(json.NewDecoder(r.Body).Decode(&p))
			p["method"] = r.URL.Path
			w.mu.Lock()
			w.calls = append(w.calls, p)
			w.mu.Unlock()
			return `{"ok":true,"result":{"message_id":37}}`
		default:
			t.Fatal("unexpected method")
			return ""
		}
	})
	return w
}
func (w *panelTest) snapshot() []obj {
	w.mu.Lock()
	defer w.mu.Unlock()
	return append([]obj(nil), w.calls...)
}
func waitDelivery(t *testing.T, a *app) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for a.num(`select count(*) from events where state in ('control','sending','ready')`) > 0 {
		if time.Now().After(deadline) {
			t.Fatal("delivery did not settle")
		}
		time.Sleep(time.Millisecond)
	}
}
func (w *panelTest) do(input string, click bool) obj {
	w.t.Helper()
	w.seq++
	n := len(w.snapshot())
	v := obj{"from": obj{"id": 42}, "chat": obj{"id": 42, "type": "private"}, "message_id": 37}
	u := obj{"update_id": w.seq}
	if click {
		u["callback_query"] = obj{"from": v["from"], "message": v, "id": "a", "data": input}
	} else {
		v["text"] = input
		u["message"] = v
	}
	w.updates = string(encode(obj{"ok": true, "result": []obj{u}}))
	es, c, e := w.a.poll(w.b, "")
	must(e)
	w.a.accept(w.b, es, c)
	w.a.drain(w.b)
	waitDelivery(w.t, w.a)
	calls := w.snapshot()
	if len(calls) != n+1 {
		w.t.Fatalf("%s: unexpected delivery count %d", input, len(calls)-n)
	}
	p := calls[n]
	if click && (p["method"] != "/botfake/editMessageText" || p["message_id"] != float64(37)) {
		w.t.Fatalf("not edited: %v", p)
	}
	return p
}
func (w *panelTest) button(p obj, label string) string {
	w.t.Helper()
	var k struct {
		Rows [][]struct {
			Label string `json:"text"`
			Data  string `json:"callback_data"`
		} `json:"inline_keyboard"`
	}
	must(json.Unmarshal(encode(p["reply_markup"]), &k))
	found := ""
	for _, row := range k.Rows {
		for _, b := range row {
			if len(b.Data) > 64 || strings.HasPrefix(b.Label, "/") {
				w.t.Fatal(b)
			}
			if strings.Contains(b.Label, label) {
				if found != "" {
					w.t.Fatal("duplicate", label)
				}
				found = b.Data
			}
		}
	}
	if found == "" {
		w.t.Fatal("missing", label, fmt.Sprint(p))
	}
	return found
}
func TestPanelSettings(t *testing.T) {
	w := newPanelTest(t)
	p := w.do("/settings", false)
	check(t, !strings.Contains(string(encode(p)), "/stream"))
	p = w.do(w.button(p, "工具提示"), true)
	check(t, w.button(p, "工具提示") == "/verbose off")
	p = w.do(w.button(p, "权限"), true)
	p = w.do(w.button(p, "严格"), true)
	check(t, w.a.get("policy:"+w.b.route()) == "strict")
	p = w.do(w.button(p, "返回"), true)
	p = w.do("/think", false)
	p = w.do(w.button(p, "max"), true)
	check(t, strings.HasPrefix(w.button(p, "✓"), "/think max "))
	home := w.do("/help", false)
	w.button(home, "思考")
	p = w.do("/help", false)
	check(t, !strings.Contains(p["text"].(string), "/export"))
	p = w.do(w.button(p, "设置"), true)
	w.button(p, "工具提示")
	check(t, strings.Contains(w.a.reply("local", "/version"), "M3"))
}

func TestPanelHistory(t *testing.T) {
	w := newPanelTest(t)
	route := w.b.route()
	for i := 0; i < 9; i++ {
		key := fmt.Sprint(1000000000000000000 + i)
		w.a.exec("insert into turns(s,body) values(?,?)", route+"/"+key, string(encode([]msg{{Role: "user", Content: fmt.Sprintf("话题 %d\n第二行", i)}, {Role: "assistant", Content: "不作标题"}})))
	}
	w.a.put("session:"+route, "1000000000000000008")
	p := w.do("/sessions", false)
	check(t, strings.Contains(w.button(p, "✓ 话题 8"), "1000000000000000008") && !strings.Contains(fmt.Sprint(p["text"]), "1000000"))
	p = w.do(w.button(p, "下一页"), true)
	w.button(p, "上一页")
	p = w.do(w.button(p, "话题 0"), true)
	w.button(p, "✓ 话题 0")
	check(t, w.a.get("session:"+route) == "1000000000000000000")
}
func TestPanelProviderIsNotAlias(t *testing.T) {
	w := newPanelTest(t)
	w.a.cfg = loadConfig(configDir(t) + "/config.yaml")
	p := w.a.cfg.Models["primary"]
	p.Provider = "primary"
	w.a.cfg.Models["primary"] = p
	w.a.put("model:"+w.b.route(), "custom")
	m := w.do("/model", false)
	m = w.do(w.button(m, "primary"), true)
	check(t, w.a.profile(w.b.route()).Alias == "custom")
	m = w.do(w.button(m, "primary"), true)
	check(t, w.a.profile(w.b.route()).Alias == "primary")
	back := w.button(m, "返回")
	check(t, strings.HasPrefix(back, "/catalog "))
	m = w.do(back, true)
	check(t, w.button(m, "返回") == "/model")
}

func TestIdleStopPlainText(t *testing.T) {
	w := newPanelTest(t)
	m := w.do("/stop", false)
	check(t, m["text"] == "当前没有进行中的任务" && m["reply_markup"] == nil)
}

func TestPanelNavigationOrigin(t *testing.T) {
	w := newPanelTest(t)
	for _, cmd := range []string{"/settings", "/model", "/think", "/sessions", "/about", "/usage", "/queue", "/tasks", "/status"} {
		p := w.do(cmd, false)
		check(t, !strings.Contains(string(encode(p["reply_markup"])), "返回") && !strings.Contains(string(encode(p["reply_markup"])), "刷新"))
	}
	p := w.do("/help", false)
	p = w.do(w.button(p, "设置"), true)
	p = w.do(w.button(p, "切换模型"), true)
	check(t, w.button(p, "返回") == "/settings")
	p = w.do(w.button(p, "返回"), true)
	check(t, w.button(p, "返回") == "/help")
	p = w.do("/think", false)
	p = w.do(w.button(p, "max"), true)
	check(t, !strings.Contains(string(encode(p)), "返回"))
}

func TestPanelRefreshLifecycle(t *testing.T) {
	w := newPanelTest(t)
	j, ok := w.a.start(w.b.route(), 0)
	check(t, ok)
	p := w.do("/status", false)
	check(t, !strings.Contains(string(encode(p)), "返回"))
	p = w.do(w.button(p, "刷新"), true)
	check(t, !strings.Contains(string(encode(p)), "返回"))
	j.finish()
	p = w.do(w.button(p, "刷新"), true)
	check(t, p["reply_markup"] == nil)
}

func TestPanelTask(t *testing.T) {
	w := newPanelTest(t)
	route := w.b.route()
	j, ok := w.a.start(route, 0)
	check(t, ok)
	m := w.do("/status", false)
	check(t, strings.Contains(m["text"].(string), "耗时") && strings.Contains(m["text"].(string), "子代理"))
	m = w.do(w.button(m, "刷新"), true)
	old := w.button(m, "停止")
	j.finish()
	next, ok := w.a.start(route, 0)
	check(t, ok)
	defer next.finish()
	m = w.do(old, true)
	check(t, next.ctx.Err() == nil && m["text"] == "当前没有进行中的任务" && m["reply_markup"] == nil)
	m = w.do("/status", false)
	m = w.do(w.button(m, "停止"), true)
	check(t, m["text"] == "已停止" && m["reply_markup"] == nil)
	check(t, next.ctx.Err() != nil)
}

func TestPanelMarkdown(t *testing.T) {
	w := newPanelTest(t)
	s := "🧭 **重点** 与 `x < y`\n\n> 引用\n\n```go\n" + strings.Repeat("汉🧭", 2100) + "\n```\n\n[官网](https://example.org) <b>原文</b>"
	state, _ := w.a.deliver(w.b, "chat", s, "")
	check(t, state == "sent" && len(w.calls) > 1)
	kinds := map[string]int{}
	full := ""
	for _, p := range w.calls {
		text := p["text"].(string)
		full += text
		size := 0
		for _, r := range text {
			size += utf16.RuneLen(r)
		}
		check(t, size <= 3600 && p["reply_markup"] == nil)
		es, _ := p["entities"].([]any)
		for _, v := range es {
			e := v.(obj)
			kind := e["type"].(string)
			kinds[kind]++
			start := int(e["offset"].(float64))
			n := int(e["length"].(float64))
			check(t, n > 0 && start+n <= size)
			if kind == "bold" {
				check(t, start == 3 && n == 2)
			}
			if kind == "pre" {
				check(t, e["language"] == "go")
			}
			if kind == "text_link" {
				check(t, e["url"] == "https://example.org")
			}
		}
	}
	check(t, strings.Contains(full, "<b>原文</b>") && !strings.Contains(full, "**") && strings.Count(full, "汉🧭") == 2100)
	for _, v := range []string{"bold", "code", "blockquote", "pre", "text_link"} {
		if kinds[v] == 0 {
			t.Fatal("missing entity", v)
		}
	}
	check(t, kinds["pre"] >= 2)
	w.a.deliver(w.b, "chat", "设置 · **普通回复**", "")
	check(t, w.calls[len(w.calls)-1]["reply_markup"] == nil)
}

type panelTransport func(*http.Request) (*http.Response, error)

func (f panelTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestPanelDeliveryRecovery(t *testing.T) {
	for _, tt := range []struct {
		desc, input, ref, state string
		attempts                int
	}{
		{"message is not modified", "/settings", "edit:37", "sent", 1},
		{"message to edit not found", "/settings", "edit:37", "sent", 2},
		{"timeout", "/settings", "edit:37", "unknown", 1},
		{"can't parse entities", "chat", "", "sent", 2},
	} {
		t.Run(tt.desc, func(t *testing.T) {
			w := newPanelTest(t)
			n := 0
			w.a.http.Transport = panelTransport(func(r *http.Request) (*http.Response, error) {
				n++
				var v obj
				must(json.NewDecoder(r.Body).Decode(&v))
				if n == 1 {
					if tt.desc == "timeout" {
						return nil, io.ErrUnexpectedEOF
					}
					if tt.input == "chat" {
						check(t, v["entities"] != nil)
					}
					return &http.Response{StatusCode: 400, Body: io.NopCloser(strings.NewReader(string(encode(obj{"ok": false, "description": "Bad Request: " + tt.desc}))))}, nil
				}
				check(t, strings.HasSuffix(r.URL.Path, "sendMessage") && v["entities"] == nil)
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"ok":true,"result":{"message_id":88}}`))}, nil
			})
			state, _ := w.a.deliver(w.b, tt.input, "**test**", tt.ref)
			check(t, state == tt.state && n == tt.attempts)
		})
	}
}

func TestQueuePanelMatchesSnapshot(t *testing.T) {
	w := newPanelTest(t)
	r := w.b.route()
	for _, v := range []string{"one", "two"} {
		w.a.exec("insert into events(route,input,state) values(?,?,'pending')", r, v)
	}
	page := w.a.panel(r, "/queue", "ignored")
	data := w.button(obj{"text": page.text, "reply_markup": keyboard(page.items)}, "确认清空 2")
	check(t, strings.Contains(page.text, "one") && strings.Contains(page.text, "two") && strings.HasPrefix(data, "/dropqueue "))
	key := strings.TrimPrefix(data, "/dropqueue ")
	w.a.exec("update events set input='replaced' where route=? and input='two'", r)
	stale := w.a.panel(r, "/dropqueue "+key, w.a.task(r, "/dropqueue "+key))
	raw := string(encode(keyboard(stale.items)))
	t.Logf("text=%q raw=%s key=%s", stale.text, raw, key)
	check(t, strings.Contains(stale.text, "已变化") && !strings.Contains(raw, "dropqueue"))
	fresh := w.a.panel(r, "/queue", "")
	check(t, strings.Contains(fresh.text, "replaced") && w.button(obj{"text": fresh.text, "reply_markup": keyboard(fresh.items)}, "确认清空 2") != "/dropqueue "+key)
}
