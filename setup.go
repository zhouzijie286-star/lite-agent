package main

import (
	"bufio"
	"fmt"
	"go.yaml.in/yaml/v3"
	"golang.org/x/term"
	"os"
	"strings"
)

var input = bufio.NewReader(os.Stdin)

func ask(label string) string {
	fmt.Print(label + " ")
	s, e := input.ReadString('\n')
	if e != nil {
		panic("input closed")
	}
	return strings.TrimSpace(s)
}
func secret(label string) string {
	if !term.IsTerminal(0) {
		return ask(label)
	}
	fmt.Print(label + " ")
	b, e := term.ReadPassword(0)
	must(e)
	fmt.Println()
	return strings.TrimSpace(string(b))
}
func configPrompt() ([]byte, config) {
	name := "custom"
	endpoint := strings.TrimRight(ask("HTTPS API 根地址（含版本路径）："), "/")
	model := ask("真实模型名：")
	env := ask("密钥环境变量名（回车用 LITE_MODEL_KEY，不要输入密钥）：")
	if env == "" {
		env = "LITE_MODEL_KEY"
	}
	models := map[string]modelSpec{name: {Profile: profile{Model: model}}}
	v := provider{Endpoint: endpoint, KeyEnv: env, Models: models}
	f := configFile{Default: name, Providers: map[string]provider{name: v}}
	b, e := yaml.Marshal(f)
	must(e)
	cfg, e := parseConfig(b)
	must(e)
	return b, cfg
}
func (a *app) setup() {
	fmt.Println("中文设置：模型密钥仅从环境变量读取。对话、人格、偏好和相关记忆将发送到所选模型。")
	a.ensureConfig()
	p := a.cfg.Models[a.cfg.Default]
	if strings.TrimSpace(os.Getenv(p.KeyEnv)) == "" {
		fmt.Println("请设置", p.KeyEnv, "后重新运行 setup。未发送请求。")
		panic("missing environment")
	}
	if ask("向 "+p.Endpoint+" 验证默认模型 "+p.Alias+"，可能计费，输入 y 同意：") != "y" {
		panic("cancel")
	}
	if s, ok := a.model([]msg{{Role: "user", Content: "只回复 OK"}}); !ok {
		fmt.Println(s)
		panic("verification failed")
	}
	a.welcome()
	fmt.Println("配置完成。运行 lite-agent bind tg 或 bind wx 可绑定手机。")
}
func (a *app) ensureConfig() {
	if a.cfg.Default == "" {
		b, cfg := configPrompt()
		save(a.dir+"config.yaml", b)
		a.cfg = cfg
	} else {
		fmt.Println("沿用现有 config.yaml，不覆盖；新增模型请编辑 providers。")
	}
}
func (a *app) welcome() {
	if a.get("done") == "" {
		if n := ask(read(a.ws + "BOOTSTRAP.md")); n != "" && ask("确认写入 USER.md？y") == "y" {
			p := a.ws + "USER.md"
			f, e := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0600)
			must(e)
			_, e = fmt.Fprintln(f, "\n称呼："+n)
			must(e)
			must(f.Close())
		}
		a.put("done", "yes")
	}
}
