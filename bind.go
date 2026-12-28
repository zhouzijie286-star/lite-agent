package main

import (
	"encoding/json"
	"fmt"
	"github.com/skip2/go-qrcode"
	"net/url"
	"strings"
	"time"
)

func (a *app) loginWX() binding {
	base := "https://ilinkai.weixin.qq.com/ilink/bot/"
	var q struct{ Qrcode, Qrcode_img_content string }
	if a.request(base+"get_bot_qrcode?bot_type=3", obj{"local_token_list": []string{}}, nil, &q) != 200 || q.Qrcode == "" || q.Qrcode_img_content == "" {
		panic(offline)
	}
	qr, e := qrcode.New(q.Qrcode_img_content, qrcode.Medium)
	must(e)
	fmt.Println("请用本人微信扫码，不要分享二维码：")
	fmt.Println(qr.ToSmallString(false))
	params := url.Values{"qrcode": {q.Qrcode}}
	for end := time.Now().Add(4 * time.Minute); time.Now().Before(end); time.Sleep(time.Second) {
		var r struct{ Status, Bot_token, Ilink_bot_id, Ilink_user_id, Baseurl string }
		if a.request(base+"get_qrcode_status?"+params.Encode(), nil, wxHeaders(""), &r) != 200 {
			panic(offline)
		}
		switch {
		case strings.Contains(r.Status, "need_verifycode"):
			params.Set("verify_code", secret("手机验证码："))
		case r.Status == "scaned":
			params.Del("verify_code")
		case r.Status == "confirmed":
			u, e := url.Parse(r.Baseurl)
			must(e)
			if u.Scheme != "https" || !strings.HasSuffix(u.Host, ".weixin.qq.com") || u.User != nil || r.Bot_token == "" || r.Ilink_bot_id == "" || r.Ilink_user_id == "" {
				panic(offline)
			}
			return binding{"wx", r.Ilink_bot_id, r.Ilink_user_id, r.Bot_token, "https://" + u.Host}
		case r.Status != "wait" && r.Status != "scaned_but_redirect":
			panic(offline)
		}
	}
	panic(offline)
}
func (a *app) bind(kind string) {
	var b binding
	switch kind {
	case "tg":
		b.Kind = "tg"
		b.Token = secret("在 @BotFather 用 /newbot 创建独立机器人，输入 Token：")
		var r struct {
			OK     bool
			Result struct {
				ID       int64
				Username string
			}
		}
		if a.request(b.tg("getMe"), obj{}, nil, &r) != 200 || !r.OK || r.Result.ID == 0 {
			panic(offline)
		}
		b.Account = fmt.Sprint(r.Result.ID)
		fmt.Println("机器人 @" + r.Result.Username)
	case "wx":
		b = a.loginWX()
	default:
		panic("channel")
	}
	p := pair{randomID()[:16], time.Now().Add(3 * time.Minute)}
	fmt.Println("请在三分钟内私聊发送：/pair", p.code)
	c := a.get(b.cursor())
	for time.Now().Before(p.until) {
		list, next, e := a.poll(b, c)
		must(e)
		for i, v := range list {
			if b.Owner != "" && b.Owner != v.From {
				continue
			}
			if p.take(v) {
				if ask(fmt.Sprintf("核对本人账号 %q，确认绑定或替换？y", v.From)) != "y" || time.Now().After(p.until) {
					panic("cancel")
				}
				b.Owner = v.From
				ref := randomID()
				save(a.dir+"secrets/"+ref, []byte(b.Token))
				b.Token = ref
				a.put("binding:"+kind, string(encode(b)))
				must(a.accept(b, list[i+1:], next))
				fmt.Println("已绑定，运行 lite-agent serve 后发送文字测试。")
				return
			}
		}
		c = next
	}
	panic(offline)
}
func (a *app) load(k string) binding {
	var b binding
	if raw := a.get("binding:" + k); raw != "" {
		must(json.Unmarshal([]byte(raw), &b))
		b.Token = read(a.dir + "secrets/" + b.Token)
	}
	return b
}
func (a *app) serve() {
	a.recoverSends()
	a.sweepEventFiles()
	n := 0
	for _, k := range []string{"tg", "wx"} {
		b := a.load(k)
		if b.Token == "" {
			continue
		}
		n++
		if b.Kind == "tg" {
			go func() {
				ticker := time.NewTicker(5 * time.Second)
				defer ticker.Stop()
				for {
					a.tickTimers(b, time.Now())
					<-ticker.C
				}
			}()
			a.notices.Store(b.route(), func(note string) { a.send(b, note, "", nil) })
			if !a.register(b) {
				fmt.Println("菜单注册失败，仍可使用 /help")
			}
		}
		wake := make(chan struct{}, 1)
		wake <- struct{}{}
		go func() {
			for range wake {
				a.drain(b)
			}
		}()
		go func() {
			for a.receiveBatch(b, time.Sleep) {
				select {
				case wake <- struct{}{}:
				default:
				}
				time.Sleep(250 * time.Millisecond)
			}
		}()
	}
	if n == 0 {
		fmt.Println("请先 bind tg 或 bind wx")
		return
	}
	select {}
}

// A batch is retried only before its cursor commits. Stop this channel, not
// the other one, after exhausting the budget or losing authorization.
func (a *app) receiveBatch(b binding, sleep func(time.Duration)) bool {
	const attempts = 5
	key := "health:" + b.Kind
	for i := 0; i < attempts; i++ {
		events, next, err := a.poll(b, a.get(b.cursor()))
		if err == nil {
			if a.accept(b, events, next) == nil {
				if a.get("poll-paused:"+b.Kind) != "" {
					a.put("poll-paused:"+b.Kind, "")
				}
				a.put(key, "连接成功")
				a.put("poll-ok:"+b.Kind, time.Now().UTC().Format(time.RFC3339))
				return true
			}
			err = fmt.Errorf("接收保存失败")
		}
		status := err.Error()
		if err == channelAuth || i == attempts-1 {
			a.put("poll-paused:"+b.Kind, "yes")
			status += "，已暂停轮询，修复后重启 serve"
			a.put(key, status)
			fmt.Println(b.Kind, status)
			return false
		}
		delay := time.Second * (2 << i)
		if err == channelRate {
			delay = 5 * time.Second * (1 << i)
		}
		status += fmt.Sprintf("，%s 后重试（%d/%d）", delay, i+1, attempts-1)
		a.put(key, status)
		fmt.Println(b.Kind, status)
		sleep(delay)
	}
	return false
}
