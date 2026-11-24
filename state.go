package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// 「手工停止」是运行态，不是配置态：
// 之前管理台点「停止」只是把容器/tmux 停掉，什么状态都没记，
// 于是 launchd 每 5 分钟的 startAllSs.sh start（自愈）会把服务重新拉起来，
// 而且 verify_all_public / status / check 依旧 curl 它的公网地址，看起来像"停了但没停"。
//
// 现在停止动作会登记到 state.json，生成的 startAllSs.config 里多一个
// STOPPED_SERVICES='tv stock'，脚本里所有启动与探活都先过 is_stopped。

type RuntimeState struct {
	Stopped []string `json:"stopped"` // 服务 key 列表（chat/platform/scrcpy/.../mp3）
}

var stateMu sync.Mutex

func statePath() string {
	home, err := os.UserHomeDir()
	if err != nil {
		home = "/Users/51pwn"
	}
	return filepath.Join(home, ".startAllSs-admin", "state.json")
}

func loadState() RuntimeState {
	stateMu.Lock()
	defer stateMu.Unlock()
	return loadStateUnlocked()
}

func loadStateUnlocked() RuntimeState {
	var st RuntimeState
	data, err := os.ReadFile(statePath())
	if err != nil {
		return st
	}
	_ = json.Unmarshal(data, &st)
	return st
}

func saveState(st RuntimeState) error {
	stateMu.Lock()
	defer stateMu.Unlock()
	if err := os.MkdirAll(filepath.Dir(statePath()), 0o755); err != nil {
		return err
	}
	sort.Strings(st.Stopped)
	st.Stopped = dedupe(st.Stopped)
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(statePath(), data, 0o644)
}

func dedupe(in []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(in))
	for _, v := range in {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

// MarkServiceStopped 登记 / 撤销某个服务的「手工停止」状态。
func MarkServiceStopped(key string, stopped bool) error {
	key = strings.TrimSpace(key)
	if key == "" {
		return nil
	}
	st := loadState()
	cur := make([]string, 0, len(st.Stopped)+1)
	for _, k := range st.Stopped {
		if k != key {
			cur = append(cur, k)
		}
	}
	if stopped {
		cur = append(cur, key)
	}
	st.Stopped = cur
	return saveState(st)
}

func IsServiceStopped(key string) bool {
	for _, k := range loadState().Stopped {
		if k == key {
			return true
		}
	}
	return false
}
