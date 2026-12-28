package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestMobileBoundary(t *testing.T) {
	a := fixture(t)
	a.http.Transport = wire(func(*http.Request) string { t.Fatal("unexpected model request"); return "" })
	save(a.ws+"MEMORY.md", []byte("private-marker"))
	original := read(a.ws + "MEMORY.md")
	for _, kind := range []string{"local", "tg", "wx"} {
		route := binding{Kind: kind, Owner: "42"}.route()
		if kind == "local" {
			route = "local"
		}
		for _, c := range []string{"/memory", "/remember hello", "/replace private-marker => X", "/forget private-marker", "/undo", "/recall private-marker"} {
			if strings.Contains(a.reply(route, "/help"), strings.Fields(c)[0]) {
				t.Fatal(kind, c, "in help")
			}
			got := a.reply(route, c)
			if !strings.Contains(got, "未知指令") || read(a.ws+"MEMORY.md") != original {
				t.Fatal(kind, c, "not blocked")
			}
		}
	}
	check(t, strings.Contains(a.system(), "private-marker"))
	var names []string
	for _, it := range menu {
		names = append(names, strings.Fields(it)[0])
	}
	check(t, strings.Join(names, " ") == "model new sessions stop think help")
}

func TestQuickModel(t *testing.T) {
	w := newPanelTest(t)
	w.a.cfg = loadConfig(configDir(t) + "/config.yaml")
	r := w.b.route()
	p := w.do("/model", false)
	check(t, p["text"] == "现在在用「vendor-main」")
	check(t, !strings.Contains(string(encode(p)), "筛选") && !strings.Contains(string(encode(p)), "/pick "))
	w.button(p, "✓ direct")
	p = w.do(w.button(p, "other"), true)
	data := w.button(p, "fast")
	p = w.do(data, true)
	check(t, p["text"] == "现在在用「vendor/fast」")
	w.button(p, "✓ other")
	check(t, w.a.profile(r).Alias == "fast")
	t.Setenv("LITE_TEST_DIRECT", "")
	w.do("/model primary", false)
	check(t, w.a.profile(r).Alias == "fast")
	check(t, strings.Contains(w.a.reply("local", "/model list"), "custom"))
	t.Setenv("LITE_TEST_DIRECT", "available")
	w.a.exec("insert into turns(s,body) values(?,?)", r+"/", `[{"role":"user","content":"first"}]`)
	p = w.do("/model primary", false)
	check(t, w.a.profile(r).Alias == "fast")
	w.do(w.button(p, "新对话"), true)
	check(t, w.a.profile(r).Alias == "primary" && w.a.get("session:"+r) != "")
}
func TestStaleModelControls(t *testing.T) {
	w := newPanelTest(t)
	w.a.cfg = loadConfig(configDir(t) + "/config.yaml")
	r := w.b.route()
	w.do("/model fast", false)
	v := w.do("/think max", false)
	check(t, w.a.profile(r).Think == "" && !strings.Contains(v["text"].(string), "生效档位"))
	w.do("/stream on", false)
	check(t, !w.a.profile(r).Stream)
}

func TestBusyMenu(t *testing.T) {
	w := newPanelTest(t)
	a := w.a
	r := w.b.route()
	a.accept(w.b, []event{{ID: "100", From: "42", Text: "work"}}, "1")
	j, ok := a.start(r, 1)
	check(t, ok)
	defer j.finish()
	check(t, strings.Contains(a.reply(r, "/queue"), "0"))
	a.accept(w.b, []event{{ID: "101", From: "42", Text: "/help"}}, "2")
	waitDelivery(t, a)
	calls := w.snapshot()
	check(t, len(calls) == 1 && strings.Contains(string(encode(calls)), "当前任务"))
}
func TestIdleStopPreservesWork(t *testing.T) {
	a := fixture(t)
	a.exec("insert into events(route,input)values('r','next')")
	a.task("r", "/stop")
	check(t, a.num("select count(*) from events where state='pending'") == 1)
}
func TestUsageNoReport(t *testing.T) {
	a := fixture(t)
	a.http.Transport = wire(func(*http.Request) string { return `{"choices":[{"message":{"content":"ok"}}]}` })
	a.reply("local", "hi")
	s := a.reply("local", "/usage")
	check(t, strings.Contains(s, "未上报") && !strings.Contains(s, "还没有模型调用"))
}
func TestStrictDiary(t *testing.T) {
	a := fixture(t)
	a.put("policy:r", "strict")
	j := a.newRun("r")
	defer j.cancel()
	v, _ := j.file("write", arguments{Path: "workspace/memory/2026-01-01.md", Text: "data"})
	check(t, strings.Contains(v, "拒绝"))
}

func TestTaskAndUsageCards(t *testing.T) {
	w := newPanelTest(t)
	p := w.do("/help", false)
	w.button(p, "用量")
	p = w.do(w.button(p, "设置"), true)
	p = w.do(w.button(p, "关于"), true)
	w.button(p, "任务记录")
	r := w.b.route()
	w.a.exec("insert into turns(s,body) values(?,?)", r+"/", `[{"role":"user","content":"first"}]`)
	p = w.do("/usage", false)
	p = w.do(w.button(p, "压缩"), true)
	w.button(p, "确认")
	check(t, strings.Contains(p["text"].(string), "计费"))
	if got := w.do("/new", false); got["text"] != "已开启新对话" || got["reply_markup"] != nil {
		t.Fatalf("/new: %v", got)
	}
	p = w.do(w.button(p, "确认"), true)
	check(t, strings.Contains(p["text"].(string), "过期"))
}
func TestNoBiggerSummary(t *testing.T) {
	a := fixture(t)
	a.exec("insert into turns(s,body) values('local/',?)", `[{"role":"user","content":"short"}]`)
	a.http.Transport = wire(func(*http.Request) string {
		return `{"choices":[{"message":{"content":"` + strings.Repeat("long", 100) + `"}}]}`
	})
	a.reply("local", "/compact")
	check(t, a.summary("local/").Through == 0)
}
func TestNoStaleEffort(t *testing.T) {
	w := newPanelTest(t)
	w.a.cfg = loadConfig(configDir(t) + "/config.yaml")
	p := w.do("/think", false)
	old := w.button(p, "max")
	w.do("/model fast", false)
	w.do(old, true)
	check(t, w.a.profile(w.b.route()).Think == "")
}
func TestApprovalFeedback(t *testing.T) {
	w := newPanelTest(t)
	r := w.b.route()
	j, _ := w.a.start(r, 0)
	defer j.finish()
	j.notify = func(s string) {
		p := w.do("/deny "+strings.Fields(s)[1], true)
		check(t, strings.Contains(p["text"].(string), "已拒绝"))
	}
	check(t, !j.approve("test", arguments{}, "once"))
}

func TestRetiredCommands(t *testing.T) {
	w := newPanelTest(t)
	r := w.b.route()
	for _, cmd := range []string{"/provider", "/clear", "/agents", "/logs"} {
		check(t, strings.Contains(w.a.reply(r, cmd), "未知指令"))
	}
	for _, cmd := range []string{"/memory", "/remember x", "/forget x", "/replace x => y", "/undo", "/recall x"} {
		p := w.do(cmd, false)
		check(t, strings.Contains(p["text"].(string), "未知指令"))
		for _, input := range []string{"/help", "/settings", "/about", "/model", "/sessions", "/usage", "/status"} {
			k := w.a.panel(r, input, w.a.reply(r, input))
			for _, it := range k.items {
				if strings.HasPrefix(it.data, strings.Fields(cmd)[0]) {
					t.Fatal(input, cmd)
				}
			}
		}
	}
}
func TestRequestCapabilities(t *testing.T) {
	a := fixture(t)
	a.cfg = loadConfig(configDir(t) + "/config.yaml")
	j := a.newRun("local")
	defer j.cancel()
	p := a.cfg.Models["custom"]
	var body obj
	a.http.Transport = wire(func(q *http.Request) string {
		body = nil
		must(json.NewDecoder(q.Body).Decode(&body))
		return `{"choices":[{"message":{"content":"ok"}}]}`
	})
	ask := func() { _, e := j.askWith(p, []msg{{Role: "user", Content: "hi"}}, nil); must(e) }
	p.Think = "high"
	ask()
	check(t, body["reasoning_effort"] == "high" && body["thinking"] == nil && body["max_tokens"] != nil)
	p.Model = "grok-4.7"
	p.Think = "ultra"
	ask()
	check(t, body["reasoning_effort"] == "ultra" && body["thinking"] == nil)
	p.Model = "vendor-main"
	p.Think = "none"
	ask()
	check(t, body["reasoning_effort"] == "none" && body["thinking"] == nil)
}
func TestPreviewBoundToModel(t *testing.T) {
	w := newPanelTest(t)
	a := w.a
	a.cfg = loadConfig(configDir(t) + "/config.yaml")
	for n, p := range a.cfg.Models {
		p.Stream = true
		a.cfg.Models[n] = p
	}
	old := w.button(w.do("/settings", false), "回复预览")
	w.do("/model fast", false)
	m := w.do(old, true)
	check(t, strings.Contains(m["text"].(string), "过期") && strings.Contains(w.button(m, "回复预览"), " on"))
}
func TestQueueSnapshot(t *testing.T) {
	a := fixture(t)
	for _, v := range []string{"work", "next"} {
		a.exec("insert into events(route,input)values('r',?)", v)
	}
	j, ok := a.start("r", 1)
	check(t, ok)
	defer j.finish()
	ids, _ := a.queued("r")
	check(t, len(ids) == 1 && ids[0] == 2)
	token := choiceKey("[2]\nnext")
	a.exec("insert into events(route,input)values('r','new')")
	check(t, strings.Contains(a.task("r", "/dropqueue "+token), "未清空"))
	check(t, strings.Contains(a.task("r", "/dropqueue "+choiceKey("[2 3]\nnext\nnew")), "已取消"))
	check(t, a.num("select count(*) from events where state='pending' and id=1") == 1)
}

func TestGrokEffortMenu(t *testing.T) {
	w := newPanelTest(t)
	r := w.b.route()
	w.a.cfg = loadConfig(configDir(t) + "/config.yaml")
	p := w.a.cfg.Models["fast"]
	p.Model = "grok-4.7"
	w.a.cfg.Models["fast"] = p
	w.a.put("model:"+r, "fast")
	page := w.do("/think", false)
	markup := string(encode(page["reply_markup"]))
	var ultra string
	for _, v := range []string{"none", "minimal", "low", "medium", "high", "xhigh", "max", "ultra"} {
		if !strings.Contains(markup, "/think "+v+" ") {
			t.Fatalf("missing %s: %s", v, markup)
		}
	}
	var k struct {
		Rows [][]struct {
			Data string `json:"callback_data"`
		} `json:"inline_keyboard"`
	}
	must(json.Unmarshal(encode(page["reply_markup"]), &k))
	for _, row := range k.Rows {
		for _, b := range row {
			if strings.HasPrefix(b.Data, "/think ultra ") {
				ultra = b.Data
			}
		}
	}
	w.do(ultra, true)
	var body obj
	w.a.http.Transport = wire(func(q *http.Request) string {
		body = nil
		must(json.NewDecoder(q.Body).Decode(&body))
		return `{"choices":[{"message":{"content":"ok"}}]}`
	})
	j := w.a.newRun(r)
	defer j.cancel()
	_, e := j.askWith(w.a.profile(r), []msg{{Role: "user", Content: "hi"}}, nil)
	must(e)
	check(t, body["reasoning_effort"] == "ultra")
	check(t, body["thinking"] == nil)
	p.Model = "grok-4.5"
	w.a.cfg.Models["fast"] = p
	w.a.put("effort:"+r+":"+w.a.profile(r).key(), "ultra")
	_, e = j.askWith(w.a.profile(r), []msg{{Role: "user", Content: "hi"}}, nil)
	must(e)
	check(t, body["reasoning_effort"] == "ultra")
}

func TestThinkMarkMatchesRequest(t *testing.T) {
	w := newPanelTest(t)
	r := w.b.route()
	w.a.cfg = loadConfig(configDir(t) + "/config.yaml")
	p := w.a.cfg.Models["fast"]
	p.Think = ""
	w.a.cfg.Models["fast"] = p
	w.a.put("model:"+r, "fast")
	page := w.a.panel(r, "/think", w.a.think(r, "/think"))
	raw := string(encode(page))
	check(t, strings.Contains(page.text, "跟随接口默认") && !strings.Contains(raw, "✓"))
	p.Think = "low"
	w.a.cfg.Models["fast"] = p
	page = w.a.panel(r, "/think", w.a.think(r, "/think"))
	check(t, strings.Contains(w.button(obj{"reply_markup": keyboard(page.items)}, "✓"), "/think low "))
}
