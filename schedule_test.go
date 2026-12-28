package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

var timerBot = binding{Kind: "tg", Account: "bot", Owner: "42", Token: "dummy-bot"}

func TestM4Reminder(t *testing.T) {
	a := fixture(t)
	b := timerBot
	r := b.route()
	sent := 0
	a.http.Transport = wire(func(q *http.Request) string {
		if q.URL.String() != b.tg("sendMessage") {
			t.Fatal("unexpected request; reminder must not call a model")
		}
		var x obj
		must(json.NewDecoder(q.Body).Decode(&x))
		check(t, x["chat_id"] == "42" && x["text"] == "喝杯水")
		sent++
		return `{"ok":true,"result":{"message_id":17}}`
	})
	ans := a.reply(r, "/schedule once 2099-01-02T09:00 喝杯水")
	if !strings.Contains(ans, "已创建") {
		t.Fatal(ans)
	}
	due := time.Date(2099, 1, 2, 1, 0, 0, 0, time.UTC)
	a.tickTimers(b, due.Add(-time.Second))
	check(t, sent == 0)
	other := b
	other.Owner = "43"
	a.tickTimers(other, due)
	check(t, sent == 0)
	a.tickTimers(b, due)
	a.tickTimers(b, due.Add(time.Minute))
	check(t, sent == 1 && strings.Contains(a.reply(r, "/schedule"), "已送达") && a.num("select count(*) from turns") == 0)
}

func TestM4QuietRestart(t *testing.T) {
	a := fixture(t)
	b := timerBot
	r := b.route()
	now := time.Date(2030, 1, 1, 12, 0, 0, 0, time.UTC)
	if got := a.schedule(r, "zone Asia/Tokyo", now); !strings.Contains(got, "Asia/Tokyo") {
		t.Fatal(got)
	}
	a.schedule(r, "quiet 22:00-07:00", now)
	check(t, strings.Contains(a.schedule(r, "daily 23:30 测试", now), "已创建"))
	a.http.Transport = wire(func(q *http.Request) string { t.Fatal("sent during quiet"); return "" })
	a.tickTimers(b, now.Add(3*time.Hour))
	check(t, strings.Contains(a.reply(r, "/schedule"), "静默"))
	must(a.db.Close())
	a = open(strings.TrimSuffix(a.dir, "/"))
	defer a.db.Close()
	sent := 0
	a.http.Transport = wire(func(q *http.Request) string { sent++; return `{"ok":true,"result":{"message_id":17}}` })
	wake := now.Add(58 * time.Hour)
	a.tickTimers(b, wake)
	a.tickTimers(b, wake)
	got := a.reply(r, "/schedule")
	if sent != 1 || !strings.Contains(got, "补发") || !strings.Contains(got, "2030-01-04T23:30") {
		t.Fatal(got, sent)
	}
	a.reply(r, "/schedule cancel 1")
	a.tickTimers(b, wake.Add(24*time.Hour))
	check(t, sent == 1)
}
func TestM4TimerIDAndFailure(t *testing.T) {
	a := fixture(t)
	b := timerBot
	r := b.route()
	n := 0
	a.http.Transport = panelTransport(func(q *http.Request) (*http.Response, error) {
		n++
		if n == 1 {
			return &http.Response{StatusCode: 403, Body: http.NoBody}, nil
		}
		return nil, http.ErrHandlerTimeout
	})
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	for range 2 {
		a.schedule(r, "once 2030-01-01T10:00 测试", now)
	}
	a.tickTimers(b, now.Add(3*time.Hour))
	a.tickTimers(b, now.Add(4*time.Hour))
	got := a.reply(r, "/schedule")
	check(t, n == 2 && strings.Contains(got, "投递失败") && strings.Contains(got, "未知"))
	a.exec(`update timers set state='执行中' where id=1`)
	must(a.db.Close())
	a = open(strings.TrimSuffix(a.dir, "/"))
	defer a.db.Close()
	check(t, strings.Contains(a.reply(r, "/schedule"), "中断"))
}
func TestM4DST(t *testing.T) {
	a := fixture(t)
	b := timerBot
	r := b.route()
	n := 0
	a.http.Transport = wire(func(*http.Request) string { n++; return `{"ok":true,"result":{"message_id":1}}` })
	now := time.Date(2026, 11, 1, 4, 0, 0, 0, time.UTC)
	a.schedule(r, "zone America/New_York", now)
	if got := a.schedule(r, "daily 01:30 测试", now); !strings.Contains(got, "已创建") {
		t.Fatal(got)
	}
	a.tickTimers(b, now.Add(90*time.Minute))
	a.tickTimers(b, now.Add(150*time.Minute))
	check(t, n == 1)
}

func TestM4SmartIsolation(t *testing.T) {
	a := fixture(t)
	b := timerBot
	r := b.route()
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	save(a.ws+"MEMORY.md", []byte("hiddenMemory"))
	a.exec(`insert into turns(s,body) values(?,?)`, r+"/", `[{"role":"user","content":"hiddenTurn"}]`)
	a.put("session:"+r, "front")
	a.exec(`update turns set s=?`, r+"/front")
	model, sent := 0, 0
	a.http.Transport = wire(func(q *http.Request) string {
		var x obj
		must(json.NewDecoder(q.Body).Decode(&x))
		switch q.URL.String() {
		case b.tg("sendMessage"):
			sent++
			check(t, x["text"] == "背景结果" && x["chat_id"] == b.Owner)
			return `{"ok":true,"result":{"message_id":18}}`
		case "https://model.invalid/chat/completions":
			model++
			body := string(encode(x["messages"]))
			if !strings.Contains(body, "授权内容") || strings.Contains(body, "hidden") || x["tools"] != nil {
				t.Fatal("wrong model scope")
			}
			return `{"usage":{"prompt_tokens":12,"completion_tokens":9},"choices":[{"message":{"content":"背景结果"}}]}`
		}
		t.Fatal("other destination")
		return ""
	})
	got := a.schedule(r, "smart daily 09:00 授权内容", now)
	if !strings.Contains(got, "已创建") {
		t.Fatal(got)
	}
	a.tickTimers(b, now.Add(time.Hour))
	check(t, sent == 1 && model == 1 && a.num("select count(*) from turns") == 1 && a.num("select count(*) from request_counts where route=?", r) == 0 && a.num("select count(*) from metering where route<>?", r) == 1)
	p := a.profile(r)
	p.RequestPath = "/changed"
	a.cfg.Models[p.Alias] = p
	a.tickTimers(b, now.Add(25*time.Hour))
	check(t, model == 1 && strings.Contains(a.reply(r, "/schedule"), "配置已变"))
}
func TestM4Heartbeat(t *testing.T) {
	a := fixture(t)
	b := timerBot
	r := b.route()
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	save(a.ws+"HEARTBEAT.md", []byte("仅这条"))
	n := 0
	a.http.Transport = wire(func(q *http.Request) string {
		if q.URL.Host != "model.invalid" {
			t.Fatal("unexpected push")
		}
		var x obj
		must(json.NewDecoder(q.Body).Decode(&x))
		check(t, strings.Contains(string(encode(x)), "仅这条"))
		n++
		return `{"choices":[{"message":{"content":"NO_REPLY"}}]}`
	})
	a.tickTimers(b, now)
	check(t, n == 0)
	if got := a.schedule(r, "heartbeat 60", now); !strings.Contains(got, "已创建") {
		t.Fatal(got)
	}
	a.tickTimers(b, now.Add(59*time.Minute))
	check(t, n == 0)
	a.tickTimers(b, now.Add(time.Hour))
	check(t, n == 1)
	save(a.ws+"HEARTBEAT.md", []byte("未授权替换"))
	a.tickTimers(b, now.Add(2*time.Hour))
	check(t, n == 1 && strings.Contains(a.reply(r, "/schedule"), "变更"))
	a.schedule(r, "heartbeat off", now.Add(2*time.Hour))
	a.tickTimers(b, now.Add(3*time.Hour))
	check(t, n == 1)
}

func TestM4SchedulePrivacy(t *testing.T) {
	a := fixture(t)
	b := timerBot
	r := b.route()
	check(t, strings.Contains(a.reply("local", "/schedule"), "Telegram") && strings.Contains(a.reply(binding{Kind: "wx"}.route(), "/schedule"), "Telegram"))
	if pageTarget("/schedule") != "/schedule" {
		t.Error("menu return missing")
	}
	a.http.Transport = wire(func(q *http.Request) string { return `{"ok":true,"result":{"message_id":17}}` })
	must(a.accept(b, []event{{ID: "1", From: "43", Text: "/schedule daily 08:00 别人"}, {ID: "2", From: b.Owner, Text: "/schedule daily 08:00 memory-only"}}, "2"))
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && a.num(`select count(*) from events where state='sent'`) == 0 {
		time.Sleep(time.Millisecond)
	}
	check(t, a.num(`select count(*) from timers`) == 0 && a.num(`select count(*) from events`) == 1)
	if a.num(`select count(*) from events where input like '%memory-only%'`) > 0 {
		t.Error("rejected credential retained")
	}
	if !strings.Contains(a.reply(r, "/schedule"), "心跳：关闭") {
		t.Error("missing default heartbeat state")
	}
}

func TestM4TimerChannelPause(t *testing.T) {
	a := fixture(t)
	b := timerBot
	r := b.route()
	n := 0
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)

	a.schedule(r, "once 2030-01-01T09:00 待恢复", now)
	a.http.Transport = panelTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 401, Body: http.NoBody}, nil
	})
	check(t, !a.receiveBatch(b, func(time.Duration) {}))
	n = 0
	a.http.Transport = wire(func(*http.Request) string { n++; return `{"ok":true,"result":{"message_id":9}}` })
	a.tickTimers(b, now.Add(time.Hour))
	if n != 0 {
		t.Error("attempt while channel paused")
	}
	if !strings.Contains(a.reply(r, "/schedule"), "暂停") {
		t.Error("no visible reason")
	}
	a.http.Transport = wire(func(*http.Request) string { return `{"ok":true,"result":[]}` })
	check(t, a.receiveBatch(b, func(time.Duration) {}))
	a.http.Transport = wire(func(*http.Request) string { n++; return `{"ok":true,"result":{"message_id":9}}` })
	a.tickTimers(b, now.Add(2*time.Hour))
	check(t, n == 1)
}
func TestM4TimerMenuAndIngress(t *testing.T) {
	a := fixture(t)
	b := timerBot
	r := b.route()
	check(t, strings.Contains(string(encode(keyboard(a.panel(r, "/help", "").items))), "/schedule"))
	commands := []event{{ID: "100", From: b.Owner, Text: "/schedule once 2099-01-01T09:00 喝水"}, {ID: "101", From: b.Owner, Text: "/schedule daily 08:00 非菜单操作", Handle: "33"}}
	a.http.Transport = wire(func(*http.Request) string { return `{"ok":true,"result":{"message_id":8}}` })
	for range 2 {
		must(a.accept(b, commands, "102"))
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) && a.num(`select count(*) from events where state in ('sending','ready','control')`) > 0 {
		time.Sleep(time.Millisecond)
	}
	check(t, a.num(`select count(*) from timers`) == 1)
	if !strings.Contains(a.reply(r, "/schedule"), "喝水") {
		t.Error("cannot distinguish timers")
	}
}

func TestM4SmartRecheck(t *testing.T) {
	a := fixture(t)
	b := timerBot
	r := b.route()
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	p := a.profile(r)
	p.TaskSeconds = 10
	a.cfg.Default = "other"
	o := p
	o.Alias = "other"
	o.TaskSeconds = 300
	a.cfg.Models["other"] = o
	a.cfg.Models[p.Alias] = p
	a.put("model:"+r, p.Alias)
	requests := 0
	a.http.Transport = wire(func(q *http.Request) string {
		requests++
		if q.URL.Host != "model.invalid" {
			t.Error("posted to paused channel")
			return `{"ok":true,"result":{"message_id":6}}`
		}
		if deadline, ok := q.Context().Deadline(); !ok || time.Until(deadline) > 11*time.Second {
			t.Error("wrong task timeout")
		}
		a.put("poll-paused:tg", "yes")
		return `{"choices":[{"message":{"content":"后台结果"}}]}`
	})
	check(t, strings.Contains(a.schedule(r, "smart once 2030-01-01T09:00 测试", now), "已创建"))
	a.tickTimers(b, now.Add(time.Hour))
	check(t, requests == 1 && strings.Contains(a.reply(r, "/schedule"), "未投递"))
}
func TestM4TimerRateBoundary(t *testing.T) {
	a := fixture(t)
	b := timerBot
	r := b.route()
	now := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	calls := 0
	a.http.Transport = panelTransport(func(q *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			a.schedule(r, "quiet 09:00-10:00", now)
			return &http.Response{StatusCode: 429, Body: http.NoBody}, nil
		}
		return &http.Response{StatusCode: 403, Body: http.NoBody}, nil
	})
	a.schedule(r, "once 2030-01-01T09:00 喝水", now)
	a.tickTimers(b, now.Add(time.Hour))
	if calls != 1 {
		t.Error("timer retried inside quiet hours")
	}
}
