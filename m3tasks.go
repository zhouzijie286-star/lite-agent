package main

import (
	"fmt"
	"strings"
	"time"
)

const idleStopReply = "当前没有进行中的任务"

func control(t string) bool {
	cmd, _, _ := strings.Cut(t, " ")
	switch cmd {
	case "/schedule", "/status", "/stop", "/stopall", "/tasks", "/queue", "/dropqueue", "/approve", "/deny", "/steer":
		return true
	}
	return false
}
func (a *app) task(route, text string) string {
	cmd, arg, _ := strings.Cut(text, " ")
	if cmd == "/schedule" {
		return a.schedule(route, arg, time.Now())
	}
	if cmd == "/stopall" {
		return "请先用 /stop 停止当前任务，再用 /queue 查看待处理消息。"
	}
	if cmd == "/dropqueue" {
		return a.dropQueue(route, arg)
	}
	if wechat(route) && (cmd == "/approve" || cmd == "/deny") {
		return "微信暂不支持审批，需批准的操作会被拒绝。"
	}
	if cmd == "/tasks" {
		rows, e := a.db.Query("select id,state,calls,used from jobs where route=? order by rowid desc limit 15", route)
		must(e)
		defer rows.Close()
		lines := []string{"最近任务"}
		for rows.Next() {
			var id, state string
			var calls, used int
			must(rows.Scan(&id, &state, &calls, &used))
			if state == "运行" {
				lines = append(lines, id[:8]+" 运行中，实时进度见当前任务")
				continue
			}
			lines = append(lines, fmt.Sprintf("%s %s 调用 %d，预算 %d", id[:8], state, calls, used))
		}
		must(rows.Err())
		return strings.Join(lines, "\n")
	}
	if cmd == "/queue" {
		return a.queueText(route)
	}
	v, ok := a.runs.Load(route)
	if !ok {
		if cmd == "/stop" {
			return idleStopReply
		}
		if cmd == "/approve" || cmd == "/deny" {
			return "当前空闲，审批无效或已过期。"
		}
		return fmt.Sprintf("%s 空闲，待核实 %d", a.profile(route).Alias, a.num("select count(*) from effects where route=? and state in ('started','unknown')", route))
	}
	j := v.(*run)
	j.mu.Lock()
	defer j.mu.Unlock()
	switch cmd {
	case "/stop":
		if j.ctx.Err() != nil || (arg != "" && arg != j.id) {
			return idleStopReply
		}
		j.ticket = ""
		if j.event != 0 {
			a.exec("update events set state='cancelled' where id=? and state in ('pending','receiving')", j.event)
		}
		j.cancel()
		return "已停止"
	case "/approve", "/deny":
		if j.ctx.Err() != nil || arg == "" || arg != j.ticket || !time.Now().Before(j.deadline) {
			return "审批无效或已过期"
		}
		j.ticket = ""
		j.decision <- cmd == "/approve"
		if cmd == "/deny" {
			return "已拒绝本次操作。"
		}
		return "已批准本次操作，等待执行结果。"
	case "/steer":
		if j.compacting {
			return "压缩期间不能追加要求。"
		}
		if arg != "" && j.ctx.Err() == nil {
			j.steer = append(j.steer, arg)
			if j.ticket != "" {
				j.ticket = ""
				j.decision <- false
				return "已拒绝待审批操作，补充要求已接收。"
			}
			return "已接收补充要求，任务若有后续步骤会尝试处理。"
		}
	}
	return fmt.Sprintf("%s %s %s 调用 %d/%s，子代理 %d，排队 %d，预算占用 %d/%s", j.p.Alias, j.id[:8], j.phase, j.calls, quota(j.p.Calls), j.active, j.queued, j.used, quota(j.p.Tokens)) + j.workerWait()
}

// Caller holds j.mu.
func (j *run) workerWait() string {
	if j.queued > 0 {
		return fmt.Sprintf("\n等待子任务并发名额（上限 %d）", max(1, j.p.Workers))
	}
	return ""
}
func (a *app) start(route string, id int) (*run, bool) {
	return a.begin(route, id, false)
}
func (a *app) begin(route string, id int, compact bool) (*run, bool) {
	j := a.newRun(route)
	j.compacting = compact
	if compact {
		j.phase = "压缩历史"
	}
	j.event = id
	if f, ok := a.notices.Load(route); ok {
		j.notify = f.(func(string))
	}
	if _, busy := a.runs.LoadOrStore(route, j); busy {
		j.cancel()
		return nil, false
	}
	if id > 0 && a.num("select count(*) from events where id=? and route=? and state in ('pending','receiving')", id, route) == 0 {
		j.cancel()
		a.runs.CompareAndDelete(route, j)
		return nil, false
	}
	a.exec("insert into jobs values(?,?,'运行',0,0,?)", j.id, route, id)
	return j, true
}
func (j *run) finish() {
	failure := recover()
	defer j.a.runs.CompareAndDelete(j.route, j)
	j.mu.Lock()
	defer j.mu.Unlock()
	if failure != nil {
		j.failed = true
	}
	state := "完成"
	if j.failed {
		state = "失败"
	}
	if j.ctx.Err() != nil {
		state = "已取消或超时"
	}
	j.cancel()
	j.a.exec(`delete from kv where k glob ?`, "result:"+j.id+":*")
	j.a.exec("update jobs set state=?,calls=?,used=? where id=?", state, j.calls, j.used, j.id)
	if failure != nil {
		panic(failure)
	}
}
func quota(n int) string {
	if n == 0 {
		return "不限"
	}
	return fmt.Sprint(n)
}
