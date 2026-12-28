package main

import (
	"fmt"
	"os"
	"time"

	"database/sql"
	"encoding/json"
	"go.yaml.in/yaml/v3"
)

func failLocal(s string) { fmt.Fprintln(os.Stderr, s); os.Exit(1) }
func manage(dir, cmd string) bool {
	switch cmd {
	case "diagnose":
		diagnose(dir)
	case "repair":
		repair(dir)
	case "export":
		path := ask("含私人对话和记忆，请妥善保管。新文件路径：")
		a := open(dir)
		defer a.db.Close()
		a.exportMove(path)
		fmt.Println("已导出，不含绑定和模型配置。")
	case "restore":
		path := ask("迁移包路径：")
		if ask("仅恢复自己的可信备份到空目录，需重新配置和绑定。输入 y：") == "y" {
			restoreMove(dir, path)
			fmt.Println("已恢复。请运行 install 并重新绑定原机器人与主人账号。")
		}
	case "trust":
		pinKey(dir)
	case "upgrade":
		upgrade(dir)
	case "rollback":
		rollback(dir)
	case "uninstall":
		if ask("只卸载当前目录的内置程序，保留数据和备份？输入 y：") == "y" {
			verifyInstalled(dir)
			must(os.Remove(dir + "/bin/lite-agent"))
			fmt.Println("已卸载，个人数据仍在。")
		}
	case "quit":
	default:
		return false
	}
	return true
}
func localMenu(dir string) string {
	for {
		fmt.Println("Lite Agent · 本地管理\n1 离线诊断   2 修复模型配置   3 重新绑定 Telegram\n4 本地聊天   5 前台运行   6 安装向导   7 卸载程序\n8 导出迁移包   9 换机恢复\n10 固定发布公钥   11 签名升级   12 回滚\n0 退出")
		switch ask("请选择：") {
		case "1":
			diagnose(dir)
		case "2":
			return "repair"
		case "3":
			return "bind tg"
		case "4":
			return "chat"
		case "5":
			return "serve"
		case "6":
			return "install"
		case "7":
			return "uninstall"
		case "8":
			return "export"
		case "9":
			return "restore"
		case "10":
			return "trust"
		case "11":
			return "upgrade"
		case "12":
			return "rollback"
		case "0":
			return "quit"
		default:
			fmt.Println("请按编号选择。")
		}
	}
}
func configProblem(b []byte) (config, error) {
	if len(b) == 0 {
		return config{}, os.ErrNotExist
	}
	return parseConfig(b)
}
func checkDB(db *sql.DB) error {
	var v string
	if db.QueryRow("pragma quick_check").Scan(&v) != nil || v != "ok" {
		return fmt.Errorf("数据库完整性检查失败")
	}
	return nil
}
func diagnose(dir string) {
	fmt.Println("离线诊断（不发送请求）")
	b, e := os.ReadFile(dir + "/config.yaml")
	cfg, err := configProblem(b)
	switch {
	case os.IsNotExist(e):
		fmt.Println("尚未设置，请运行 install。")
	case e != nil || err != nil:
		fmt.Println("配置损坏或不可读，请选修复模型配置。")
	default:
		for _, p := range cfg.Models {
			state := "已设置，未验证"
			if !p.hasKey() {
				state = "缺失，请补充环境变量或选择修复"
			}
			fmt.Printf("模型 %q · %s：%s\n", p.Alias, p.KeyEnv, state)
		}
	}
	path := dir + "/data/state.db"
	if _, e = os.Stat(path); os.IsNotExist(e) {
		fmt.Println("数据库尚未初始化")
		return
	}
	db, e := sql.Open("sqlite3", path+"?mode=ro&_query_only=1")
	must(e)
	defer db.Close()
	var raw string
	if checkDB(db) != nil || db.QueryRow("select coalesce((select v from kv where k='binding:tg'),'')").Scan(&raw) != nil {
		fmt.Println("数据库异常，请检查权限或回滚。")
		return
	}
	fmt.Println("数据库检查通过")
	if raw == "" {
		fmt.Println("Telegram 尚未绑定")
		return
	}
	var tg binding
	if json.Unmarshal([]byte(raw), &tg) != nil || !skillName.MatchString(tg.Token) {
		fmt.Println("Telegram 绑定异常，请重新绑定。")
		return
	}
	st, e := os.Lstat(dir + "/secrets/" + tg.Token)
	if e != nil || !st.Mode().IsRegular() || st.Mode().Perm()&077 != 0 || st.Size() == 0 {
		fmt.Println("Telegram 凭据异常，请重新绑定。")
		return
	}
	var paused string
	if db.QueryRow("select v from kv where k='poll-paused:tg'").Scan(&paused) == nil && paused != "" {
		fmt.Println("Telegram 轮询已暂停，请检查网络和凭据后重启。")
	} else {
		fmt.Println("Telegram 已绑定，未联网验证。")
	}
}
func repair(dir string) {
	path := dir + "/config.yaml"
	b, e := os.ReadFile(path)
	if !os.IsNotExist(e) {
		must(e)
	}
	cfg, err := configProblem(b)
	var next []byte
	if err != nil {
		if ask("无法读取有效配置。备份原文件并重建单模型配置？输入 y：") != "y" {
			return
		}
		next, _ = configPrompt()
	} else {
		for _, p := range cfg.Models {
			fmt.Printf("%q · 供应商 %q · %s\n", p.Alias, p.Provider, p.KeyEnv)
		}
		p, ok := cfg.Models[ask("要修复的模型别名：")]
		if !ok {
			failLocal("别名不存在，未修改。")
		}
		key := ask("新的密钥环境变量名（不要输入密钥）：")
		if !envName.MatchString(key) {
			failLocal("请输入合法的变量名。")
		}
		if ask("同供应商模型将共用这个变量，备份后修改？输入 y：") != "y" {
			return
		}
		var doc yaml.Node
		must(yaml.Unmarshal(b, &doc))
		node := doc.Content[0]
		for _, key := range []string{"providers", p.Provider, "api_key_env"} {
			var child *yaml.Node
			for i := 0; i+1 < len(node.Content); i += 2 {
				if node.Content[i].Value == key {
					child = node.Content[i+1]
					break
				}
			}
			if child == nil || child.Anchor != "" || child.Kind == yaml.AliasNode {
				failLocal("含 YAML 引用，请手动检查；未修改。")
			}
			node = child
		}
		node.SetString(key)
		next, e = yaml.Marshal(&doc)
		must(e)
		_, e = parseConfig(next)
		must(e)
	}
	if e == nil {
		backup := path + ".bak-" + time.Now().Format("20060102-150405") + "-repair-" + randomID()[:8]
		save(backup, b)
		fmt.Println("旧配置已备份：", backup)
	}
	save(path, next)
	fmt.Println("配置已修复，未联网；密钥只从环境或本次交互读取。")
}
