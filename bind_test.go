package main

import (
	"bufio"
	"net/http"
	"strings"
	"testing"
)

func TestQR(t *testing.T) {
	a := open(t.TempDir() + "/app")
	defer a.db.Close()
	input = bufio.NewReader(strings.NewReader("1234\n"))
	i := 0
	a.http.Transport = wire(func(r *http.Request) string {
		i++
		switch i {
		case 1:
			return `{"qrcode":"test","qrcode_img_content":"offline"}`
		case 2:
			return `{"status":"need_verifycode"}`
		default:
			check(t, r.URL.Query().Get("verify_code") == "1234")
			return `{"status":"confirmed","ilink_bot_id":"robot","ilink_user_id":"owner","bot_token":"fake","baseurl":"https://ilinkai.weixin.qq.com"}`
		}
	})
	b := a.loginWX()
	check(t, b.Account == "robot" && b.Owner == "owner" && b.Token == "fake")
}
