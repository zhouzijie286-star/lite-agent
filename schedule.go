package main

import (
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"
)

func (a *app) initTimers() {
	a.exec(`create table if not exists timers(
 id integer primary key autoincrement,route text not null,kind text not null,body text not null,
 due integer not null,clock text not null,model text not null,last text not null default '',state text not null default '等待');
 create index if not exists next_timer on timers(route,due);
 update timers set state='中断，结果未知，不再重发' where state='执行中'`)
}

type timerEntry struct {
	id, due                  int64
	kind, body, clock, model string
}

const timerLayout = "2006-01-02T15:04"

func (a *app) timerZone(r string) *time.Location {
	name := a.get("timer-zone:" + r)
	if name == "" {
		name = "Asia/Shanghai"
	}
	loc, err := time.LoadLocation(name)
	must(err)
	return loc
}
func clockOK(v string) bool { _, err := time.Parse("15:04", v); return len(v) == 5 && err == nil }
func silent(v string, now time.Time) bool {
	start, end, ok := strings.Cut(v, "-")
	if !ok {
		return false
	}
	at := now.Format("15:04")
	if start < end {
		return at >= start && at < end
	}
	return at >= start || at < end
}

// Skip nonexistent wall times and choose only one occurrence of a repeated hour.
func nextDaily(now time.Time, clock string) time.Time {
	for day := 0; day < 4; day++ {
		stamp := now.AddDate(0, 0, day).Format("2006-01-02") + "T" + clock
		next, err := time.ParseInLocation(timerLayout, stamp, now.Location())
		if err == nil && next.Format(timerLayout) == stamp && next.After(now) {
			return next
		}
	}
	return time.Time{}
}
func (a *app) schedule(r, arg string, now time.Time) string {
	if !telegram(r) {
		return "定时主动发送仅支持已绑定的 Telegram 私聊。"
	}
	a.timers.Lock()
	defer a.timers.Unlock()
	loc := a.timerZone(r)
	if arg == "" {
		return a.timerList(r, loc) + "\n/schedule once 日期T时:分 提醒内容\n/schedule daily 时:分 提醒内容\n/schedule smart daily 时:分 任务（调用当前模型，仅发送任务内容）\n/schedule heartbeat 分钟数 或 off（发送 HEARTBEAT.md 给当前模型）\n/schedule zone 时区名\n/schedule quiet 23:00-08:00 或 off\n/schedule cancel 编号"
	}
	kind, rest, _ := strings.Cut(strings.TrimSpace(arg), " ")
	rest = strings.TrimSpace(rest)
	active := a.num(`select count(*) from timers where route=? and (due>0 or state='执行中')`, r)
	switch kind {
	case "heartbeat":
		if rest == "off" {
			if a.num(`select count(*) from timers where route=? and kind='heartbeat' and state='执行中'`, r) > 0 {
				return "本次正在执行，结束后请再关闭。"
			}
			a.exec(`update timers set due=0,state='已关闭' where route=? and kind='heartbeat' and due>0`, r)
			return "心跳已关闭"
		}
		if a.num(`select count(*) from timers where route=? and kind='heartbeat' and due>0`, r) > 0 {
			return "请先关闭已有心跳。"
		}
	case "zone":
		if active != 0 {
			return "请先取消未结束的任务再修改时区。"
		}
		if _, err := time.LoadLocation(rest); err != nil || rest == "" || rest == "Local" || len(rest) > 64 {
			return "请用 IANA 时区名，例如 Asia/Shanghai"
		}
		a.put("timer-zone:"+r, rest)
		return "时区已设为 " + rest
	case "quiet":
		x, y, _ := strings.Cut(rest, "-")
		if rest != "off" && (!clockOK(x) || !clockOK(y) || x == y) {
			return "格式：/schedule quiet 23:00-08:00 或 off"
		}
		a.put("timer-quiet:"+r, rest)
		return "静默：" + rest
	case "cancel":
		id, _ := strconv.ParseInt(strings.TrimPrefix(rest, "#"), 10, 64)
		res, err := a.db.Exec(`update timers set due=0,state='已取消' where route=? and id=? and due>0 and state!='执行中'`, r, id)
		must(err)
		n, err := res.RowsAffected()
		must(err)
		if n == 1 {
			return "已取消"
		}
		return "未找到待执行的任务，执行中不能撤回。"
	}
	if active >= 12 {
		return "最多同时启用 12 个任务。"
	}
	model := ""
	if kind == "smart" || kind == "heartbeat" {
		p := a.profile(r)
		if a.unavailable(r) || !p.hasKey() {
			return "模型不可用，请检查配置。"
		}
		model = timerModel(p)
		if kind == "heartbeat" {
			minutes, err := strconv.Atoi(rest)
			if err != nil || minutes < 5 || minutes > 1440 {
				return "心跳间隔为 5 到 1440 分钟。"
			}
			content := a.heartbeatText()
			if content == "" {
				return "请先检查 HEARTBEAT.md 内容、长度和权限。"
			}
			return a.addTimer(r, kind, choiceKey(content), rest, model, now.In(loc).Add(time.Duration(minutes)*time.Minute))
		}
		kind, rest, _ = strings.Cut(rest, " ")
	}
	stamp, body, _ := strings.Cut(strings.TrimSpace(rest), " ")
	body = strings.TrimSpace(body)
	if body == "" || len([]rune(body)) > 1500 || diaryPrivate.MatchString(body) || (&run{a: a}).redact(body) != body {
		return "请输入不含敏感信息的内容（最多 1500 字）。"
	}
	due, err := time.ParseInLocation(timerLayout, stamp, loc)
	clock := ""
	if kind == "daily" && clockOK(stamp) {
		clock = stamp
		due = nextDaily(now.In(loc), clock)
		if due.IsZero() {
			return "找不到有效的本地时间"
		}
	} else if kind != "once" || err != nil || due.Format(timerLayout) != stamp || !due.After(now) {
		return "请填写未来时间，格式：/schedule once 2030-01-02T09:00 喝水"
	}
	if model != "" {
		kind = "smart " + kind
	}
	return a.addTimer(r, kind, body, clock, model, due)
}
func timerModel(p profile) string {
	return choiceKey(string(encode([]string{p.key(), p.RequestPath, p.KeyEnv})))
}
func (a *app) heartbeatText() string {
	root, err := os.OpenRoot(a.ws)
	if err != nil {
		return ""
	}
	defer root.Close()
	file, err := regular(root, "HEARTBEAT.md")
	if err != nil {
		return ""
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, 6001))
	s := strings.TrimSpace(string(raw))
	if err != nil || len(raw) > 6000 || s == "未启用" || diaryPrivate.MatchString(s) || (&run{a: a}).redact(s) != s {
		return ""
	}
	return s
}
func (a *app) addTimer(r, kind, body, clock, model string, due time.Time) string {
	res, err := a.db.Exec(`insert into timers(route,kind,body,due,clock,model) values(?,?,?,?,?,?)`, r, kind, body, due.Unix(), clock, model)
	must(err)
	id, err := res.LastInsertId()
	must(err)
	return fmt.Sprintf("已创建 #%d · %s %s", id, due.Location(), due.Format(timerLayout))
}
func (a *app) timerList(r string, loc *time.Location) string {
	quiet := a.get("timer-quiet:" + r)
	if quiet == "" {
		quiet = "off"
	}
	heartbeat := "关闭"
	if a.num(`select count(*) from timers where route=? and kind='heartbeat' and due>0`, r) > 0 {
		heartbeat = "开启"
	}
	paused := a.get("poll-paused:tg") != ""
	rows, err := a.db.Query(`select id,kind,due,last,state,body from timers where route=? order by due>0 desc,id desc limit 15`, r)
	must(err)
	defer rows.Close()
	lines := []string{"定时任务 · " + loc.String() + " · 静默 " + quiet + " · 心跳：" + heartbeat}
	for rows.Next() {
		var id, due int64
		var kind, last, state, body string
		must(rows.Scan(&id, &kind, &due, &last, &state, &body))
		if paused && len(lines) == 1 {
			lines = append(lines, "渠道暂停，等待恢复后补发。")
		}
		if kind != "heartbeat" {
			kind += " · " + cut(strings.Join(strings.Fields(body), " "), 22)
		}
		next := ""
		if due > 0 {
			next = " 下次 " + time.Unix(due, 0).In(loc).Format(timerLayout)
		}
		lines = append(lines, fmt.Sprintf("#%d %s%s %s %s", id, kind, next, last, state))
	}
	must(rows.Err())
	return strings.Join(lines, "\n")
}

// Commit the claim before any external effect. Never replay a claim of unknown outcome.
func (a *app) tickTimers(b binding, now time.Time) {
	if b.Kind != "tg" || b.Owner == "" || b.Token == "" {
		return
	}
	r := b.route()
	start := time.Now()
	for range 16 {
		t, ok := a.claimTimer(r, now.Add(time.Since(start)))
		if !ok {
			return
		}
		state := a.fireTimer(b, t, now, start)
		a.exec(`update timers set state=? where id=? and state='执行中'`, state, t.id)
	}
}
func (a *app) claimTimer(r string, now time.Time) (timerEntry, bool) {
	a.timers.Lock()
	defer a.timers.Unlock()
	loc := a.timerZone(r)
	now = now.In(loc)
	if a.get("poll-paused:tg") != "" || silent(a.get("timer-quiet:"+r), now) {
		return timerEntry{}, false
	}
	var t timerEntry
	err := a.db.QueryRow(`select id,kind,body,due,clock,model from timers where route=? and due>0 and due<=? and state!='执行中' order by due,id limit 1`, r, now.Unix()).Scan(&t.id, &t.kind, &t.body, &t.due, &t.clock, &t.model)
	if err != nil {
		return t, false
	}
	last := now.Format(timerLayout)
	if now.Unix()-t.due >= 60 {
		last = "补发 " + last
	}
	var next int64
	if t.kind == "heartbeat" {
		minutes, err := strconv.Atoi(t.clock)
		must(err)
		next = now.Add(time.Duration(minutes) * time.Minute).Unix()
	} else if t.clock != "" {
		next = nextDaily(now, t.clock).Unix()
	}
	res, err := a.db.Exec(`update timers set due=?,state='执行中',last=? where route=? and id=? and due=?`, next, last, r, t.id, t.due)
	must(err)
	n, err := res.RowsAffected()
	must(err)
	return t, n == 1
}
func (a *app) fireTimer(b binding, t timerEntry, now, start time.Time) (state string) {
	defer func() {
		if recover() != nil {
			state = "执行异常，结果未知，不再重发"
		}
	}()
	r := b.route()
	text := t.body
	if t.model != "" {
		p := a.profile(r)
		if a.unavailable(r) || timerModel(p) != t.model {
			return "模型配置已变，需重新创建"
		}
		instruction := "独立定时任务，仅根据给定内容作答。没有工具，不能查看实时外部信息。"
		if t.kind == "heartbeat" {
			text = a.heartbeatText()
			if text == "" || choiceKey(text) != t.body {
				return "心跳文件变更或不可用，需重新启用"
			}
			instruction += "无事只回复 NO_REPLY。"
		}
		instruction += "当前时间：" + now.Add(time.Since(start)).In(a.timerZone(r)).Format(time.RFC3339)
		j := a.runWithProfile(fmt.Sprintf("timer:%d", t.id), p)
		defer j.cancel()
		answer, err := j.ask([]msg{{Role: "system", Content: instruction}, {Role: "user", Content: text}}, nil)
		if err != nil {
			return "模型失败：" + err.Error()
		}
		if len(answer.Calls) > 0 && string(answer.Calls) != "[]" && string(answer.Calls) != "null" {
			return "未授权工具调用，已拒绝"
		}
		text = strings.TrimSpace(answer.Content)
		if text == "" {
			return "模型返回空内容"
		}
		if t.kind == "heartbeat" && text == "NO_REPLY" {
			return "正常，无需通知"
		}
		text = cut(j.redact(text), 1800)
	}
	if a.get("poll-paused:tg") != "" {
		return "渠道已暂停，未投递"
	}
	if silent(a.get("timer-quiet:"+r), now.Add(time.Since(start)).In(a.timerZone(r))) {
		return "已进入静默，未投递"
	}
	// No deferred transport retry across a quiet period or a channel suspension.
	status, _ := a.sendWithLimit(b, tgText{body: text}, "", nil, 1)
	switch status {
	case "sent":
		return "已送达平台"
	case "failed":
		return "投递失败"
	}
	return "投递结果未知，不再重发"
}
