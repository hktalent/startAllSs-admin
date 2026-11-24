package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 单服务运行时状态与启停：不改 startAllSs.sh，直接在管理台侧按服务类型操作
//   容器类（docker-single / docker-compose）：docker inspect / docker start / docker stop
//   tmux 类：tmux has-session / new-session / kill-session（有 start/stop 脚本则优先用脚本）
//   process 类（单二进制/前台进程）：用 tmux 会话托管，按监听端口找 PID 判活、启停

type ContainerState struct {
	Name   string `json:"name"`
	Exists bool   `json:"exists"`
	State  string `json:"state"` // running | exited | created | paused | restarting | 空(不存在)
	Health string `json:"health,omitempty"`
}

type HealthInfo struct {
	URL     string `json:"url"`
	OK      bool   `json:"ok"`
	Code    int    `json:"code"`
	Error   string `json:"error,omitempty"`
	Elapsed string `json:"elapsed,omitempty"`
}

type ServiceState struct {
	Key            string           `json:"key"`
	Name           string           `json:"name"`
	Type           string           `json:"type"`
	Enabled        bool             `json:"enabled"`
	State          string           `json:"state"` // running | partial | stopped | unknown | disabled
	Label          string           `json:"label"`
	Message        string           `json:"message,omitempty"`
	Containers     []ContainerState `json:"containers"`
	TmuxSession    string           `json:"tmuxSession,omitempty"`
	TmuxRunning    bool             `json:"tmuxRunning"`
	PID            int              `json:"pid,omitempty"`
	Health         HealthInfo       `json:"health"`
	WatchdogLabel  string           `json:"watchdogLabel,omitempty"`
	WatchdogLoaded bool             `json:"watchdogLoaded"`
	Stopped        bool             `json:"stopped"` // 管理台登记的手工停止（脚本自愈/探活会跳过）
	CheckedAt      string           `json:"checkedAt"`
}

// ---------- 命令执行 ----------

// runCmd 执行命令并合并输出；超时或非零退出都返回错误（错误信息里带上输出，便于直接展示）。
func runCmd(dir string, timeout time.Duration, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.CombinedOutput()
	text := string(out)
	if ctx.Err() == context.DeadlineExceeded {
		return text, fmt.Errorf("执行超时（>%s）: %s", timeout, strings.Join(append([]string{name}, args...), " "))
	}
	if err != nil {
		msg := strings.TrimSpace(text)
		if msg == "" {
			msg = err.Error()
		}
		if len(msg) > 400 {
			msg = msg[len(msg)-400:]
		}
		return text, fmt.Errorf("%s %s 失败: %s", name, strings.Join(args, " "), msg)
	}
	return text, nil
}

// ---------- docker ----------

type dockerStateJSON struct {
	Status  string `json:"Status"`
	Running bool   `json:"Running"`
	Health  *struct {
		Status string `json:"Status"`
	} `json:"Health"`
}

// inspectContainer 查询单个容器状态。容器不存在返回 (空状态, nil)；
// Docker 守护进程/命令本身出错返回 err，便于上层区分「没有容器」和「查不到 Docker」。
func inspectContainer(name string) (ContainerState, error) {
	cs := ContainerState{Name: name}
	out, err := runCmd("", 30*time.Second, "docker", "inspect", "--format", "{{json .State}}", name)
	if err != nil {
		if isNoSuchContainer(err) {
			return cs, nil
		}
		return cs, err
	}
	var ds dockerStateJSON
	if e := json.Unmarshal([]byte(strings.TrimSpace(out)), &ds); e != nil {
		return cs, fmt.Errorf("解析 docker inspect 输出失败: %v", e)
	}
	cs.Exists = true
	cs.State = ds.Status
	if ds.Running {
		cs.State = "running"
	}
	if ds.Health != nil {
		cs.Health = ds.Health.Status
	}
	return cs, nil
}

func isNoSuchContainer(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no such object") ||
		strings.Contains(msg, "no such container") ||
		strings.Contains(msg, "not found")
}

var composeFileNames = []string{"docker-compose.yml", "docker-compose.yaml", "compose.yml", "compose.yaml"}

func findComposeFile(dir string) string {
	if dir == "" {
		return ""
	}
	for _, n := range composeFileNames {
		p := filepath.Join(dir, n)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
	}
	return ""
}

// ---------- tmux ----------

func tmuxHasSession(name string) bool {
	if name == "" {
		return false
	}
	_, err := runCmd("", 15*time.Second, "tmux", "has-session", "-t", name)
	return err == nil
}

// listenerPID 返回监听指定 TCP 端口的进程 PID（找不到返回 0）。
func listenerPID(port int) int {
	if port <= 0 {
		return 0
	}
	out, err := runCmd("", 20*time.Second, "lsof", "-nP", fmt.Sprintf("-iTCP:%d", port), "-sTCP:LISTEN", "-t")
	if err != nil {
		return 0
	}
	for _, f := range strings.Fields(out) {
		if pid, e := strconv.Atoi(f); e == nil && pid > 0 {
			return pid
		}
	}
	return 0
}

// processSessionName process 类型托管用的 tmux 会话名（默认取服务 key）。
func processSessionName(s Service) string {
	if strings.TrimSpace(s.TmuxSession) != "" {
		return s.TmuxSession
	}
	if s.Key != "" {
		return s.Key
	}
	return "sas-process"
}

// ---------- 本地探活 ----------

func probeHealth(s Service) HealthInfo {
	if s.LocalPort <= 0 {
		return HealthInfo{OK: false, Error: "未配置本地端口"}
	}
	scheme := s.LocalScheme
	if scheme == "" {
		scheme = "http"
	}
	host := s.LocalHost
	if host == "" {
		host = "127.0.0.1"
	}
	path := s.LocalHealthPath
	if path == "" {
		path = "/"
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	url := fmt.Sprintf("%s://%s:%d%s", scheme, host, s.LocalPort, path)

	client := &http.Client{
		Timeout: 8 * time.Second,
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{InsecureSkipVerify: true}, // 本机探活，允许自签证书
		},
	}
	start := time.Now()
	resp, err := client.Get(url)
	elapsed := time.Since(start).Round(time.Millisecond).String()
	if err != nil {
		msg := err.Error()
		if len(msg) > 160 {
			msg = msg[:160]
		}
		return HealthInfo{URL: url, OK: false, Error: msg, Elapsed: elapsed}
	}
	defer resp.Body.Close()
	return HealthInfo{
		URL:     url,
		OK:      resp.StatusCode >= 200 && resp.StatusCode < 400,
		Code:    resp.StatusCode,
		Elapsed: elapsed,
	}
}

// ---------- 状态采集 ----------

func collectServiceState(s Service) ServiceState {
	st := ServiceState{
		Key:        s.Key,
		Name:       s.Name,
		Type:       s.Type,
		Enabled:    s.Enabled,
		Containers: []ContainerState{},
		CheckedAt:  time.Now().Format("15:04:05"),
	}
	if !s.Enabled {
		st.State = "disabled"
		st.Label = "已停用"
		st.Message = "该服务未被纳入托管（在「编辑服务」里启用后生效）"
		return st
	}

	if s.LocalPort > 0 {
		st.Health = probeHealth(s)
	}
	if lbl := strings.TrimSpace(s.WatchdogLabel); lbl != "" {
		st.WatchdogLabel = lbl
		st.WatchdogLoaded = watchdogLoaded(lbl)
	}

	switch s.Type {
	case "tmux":
		st.TmuxSession = s.TmuxSession
		st.TmuxRunning = tmuxHasSession(s.TmuxSession)
		switch {
		case st.TmuxRunning:
			st.State = "running"
			st.Label = "运行中（tmux）"
		case st.Health.OK:
			// 会话不在但端口能通：进程由别处拉起（手工 / 其他守护），不算停止
			st.State = "running"
			st.Label = "运行中（tmux 会话缺失）"
			st.Message = "tmux 会话 " + orDash(s.TmuxSession) + " 不存在，但本地探活正常"
		default:
			st.State = "stopped"
			st.Label = "已停止"
			st.Message = "tmux 会话 " + orDash(s.TmuxSession) + " 不存在"
		}
	case "process":
		sess := processSessionName(s)
		st.TmuxSession = sess
		st.TmuxRunning = tmuxHasSession(sess)
		st.PID = listenerPID(s.LocalPort)
		switch {
		case st.PID > 0:
			st.State = "running"
			st.Label = fmt.Sprintf("运行中（PID %d）", st.PID)
		case st.Health.OK:
			st.State = "running"
			st.Label = "运行中（端口可访问）"
		case st.TmuxRunning:
			st.State = "stopped"
			st.Label = "已停止（tmux 会话残留）"
			st.Message = "tmux[" + sess + "] 还在，但端口 " + strconv.Itoa(s.LocalPort) + " 没有监听"
		default:
			st.State = "stopped"
			st.Label = "已停止"
		}
	default:
		if len(s.Containers) == 0 {
			st.State = "unknown"
			st.Label = "未知"
			st.Message = "未配置容器名"
			break
		}
		running, exists, okCount := 0, 0, 0
		var daemonErr string
		for _, c := range s.Containers {
			cs, err := inspectContainer(c)
			if err != nil {
				// 查不到 Docker 守护进程：先记下错误，再看其它容器能否查到
				if daemonErr == "" {
					daemonErr = err.Error()
				}
				st.Containers = append(st.Containers, cs)
				continue
			}
			okCount++
			st.Containers = append(st.Containers, cs)
			if cs.Exists {
				exists++
			}
			if cs.State == "running" {
				running++
			}
		}
		if okCount == 0 && daemonErr != "" {
			st.State = "unknown"
			st.Label = "未知"
			st.Message = "无法查询容器（Docker 守护进程不可用？）: " + truncate(daemonErr, 120)
			break
		}
		total := len(s.Containers)
		switch {
		case running == total:
			st.State = "running"
			st.Label = fmt.Sprintf("运行中（%d/%d 容器）", running, total)
		case running == 0 && exists == 0:
			st.State = "stopped"
			st.Label = "已停止（容器不存在）"
			st.Message = "容器均未创建，启动时需要 compose 文件或先手动创建"
		case running == 0:
			st.State = "stopped"
			st.Label = fmt.Sprintf("已停止（0/%d 容器）", total)
		default:
			st.State = "partial"
			st.Label = fmt.Sprintf("部分运行（%d/%d 容器）", running, total)
		}
	}

	return st
}

func orDash(v string) string {
	if v == "" {
		return "-"
	}
	return v
}

// collectStates 并发采集状态；onlyKey 非空时只采集该服务。返回结果按配置顺序排列。
func collectStates(services []Service, onlyKey string) []ServiceState {
	list := make([]Service, 0, len(services))
	for _, s := range services {
		if onlyKey == "" || s.Key == onlyKey {
			list = append(list, s)
		}
	}

	byKey := make(map[string]ServiceState, len(list))
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, 6)
	for _, s := range list {
		wg.Add(1)
		go func(s Service) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			st := collectServiceState(s)
			st.Stopped = IsServiceStopped(s.Key)
			mu.Lock()
			byKey[s.Key] = st
			mu.Unlock()
		}(s)
	}
	wg.Wait()

	out := make([]ServiceState, 0, len(list))
	for _, s := range list {
		if st, ok := byKey[s.Key]; ok {
			out = append(out, st)
		}
	}
	return out
}

func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// ---------- 关联的自愈守护（launchd）----------

func launchdTargetOf(label string) string {
	return fmt.Sprintf("gui/%d/%s", os.Getuid(), label)
}

func watchdogLoaded(label string) bool {
	if strings.TrimSpace(label) == "" {
		return false
	}
	_, err := runCmd("", 15*time.Second, "launchctl", "print", launchdTargetOf(label))
	return err == nil
}

func watchdogPlist(label string) string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		home = "/Users/51pwn"
	}
	return filepath.Join(home, "Library/LaunchAgents", label+".plist")
}

// setWatchdog 暂停 / 恢复与某个服务绑定的自愈守护（没有配置 label 的服务直接跳过）。
func setWatchdog(s Service, enable bool) (string, error) {
	label := strings.TrimSpace(s.WatchdogLabel)
	if label == "" {
		return "", nil
	}
	loaded := watchdogLoaded(label)
	if enable {
		if loaded {
			return "自愈守护已处于运行状态: " + label + "\n", nil
		}
		plist := strings.TrimSpace(s.WatchdogPlist)
		if plist == "" {
			plist = watchdogPlist(label)
		}
		if _, err := os.Stat(plist); err != nil {
			return "", fmt.Errorf("找不到守护 plist: %s", plist)
		}
		out, err := runCmd("", 30*time.Second, "launchctl", "bootstrap", fmt.Sprintf("gui/%d", os.Getuid()), plist)
		if err != nil {
			return "恢复自愈守护 " + label + " 失败: " + out, err
		}
		return "已恢复自愈守护: " + label + "\n", nil
	}

	if !loaded {
		return "自愈守护本来就没在加载: " + label + "\n", nil
	}
	out, err := runCmd("", 30*time.Second, "launchctl", "bootout", launchdTargetOf(label))
	if err != nil {
		return "暂停自愈守护 " + label + " 失败: " + out, err
	}
	return "已暂停自愈守护（避免停止后被自动拉起）: " + label + "\n", nil
}

// ---------- 启停 ----------

// PerformServiceAction 对单个服务执行 start / stop / restart，返回命令输出与错误。
func PerformServiceAction(s Service, action string) (string, error) {
	if !s.Enabled {
		return "", fmt.Errorf("服务 %s 未启用，请先在「编辑服务」里勾选启用", s.Key)
	}
	switch action {
	case "start":
		out, err := startService(s)
		if err != nil {
			return out, err
		}
		_ = MarkServiceStopped(s.Key, false) // 手工启动 = 解除停止态
		wd, werr := setWatchdog(s, true)
		return out + wd, werr
	case "stop":
		out, err := stopService(s)
		wd, werr := setWatchdog(s, false)
		// 登记停止态：让 startAllSs.sh 的自愈跳过它，也让探活不再 curl 它的公网地址。
		_ = MarkServiceStopped(s.Key, true)
		if err != nil {
			return out + wd, err
		}
		return out + wd, werr
	case "restart":
		var b strings.Builder
		stopOut, stopErr := stopService(s)
		b.WriteString("== stop ==\n" + stopOut + "\n")
		if stopErr != nil {
			b.WriteString("[stop 错误] " + stopErr.Error() + "\n")
		}
		time.Sleep(2 * time.Second)
		startOut, startErr := startService(s)
		b.WriteString("== start ==\n" + startOut + "\n")
		if startErr != nil {
			return b.String(), startErr
		}
		_ = MarkServiceStopped(s.Key, false) // 重启成功 = 解除停止态
		if stopErr != nil {
			return b.String(), nil // 本来就没在跑也算重启成功
		}
		return b.String(), nil
	default:
		return "", fmt.Errorf("非法 action: %s", action)
	}
}

func startService(s Service) (string, error) {
	switch s.Type {
	case "tmux":
		return startTmuxService(s)
	case "process":
		return startProcessService(s)
	}
	if len(s.Containers) == 0 {
		return "", fmt.Errorf("服务 %s 未配置容器名", s.Key)
	}

	var toStart, missing []string
	for _, c := range s.Containers {
		cs, err := inspectContainer(c)
		if err != nil {
			return "", err
		}
		switch {
		case !cs.Exists:
			missing = append(missing, c)
		case cs.State != "running":
			toStart = append(toStart, c)
		}
	}

	var b strings.Builder
	if len(toStart) == 0 && len(missing) == 0 {
		return "所有容器已在运行，无需启动", nil
	}
	if len(toStart) > 0 {
		out, err := runCmd("", 300*time.Second, "docker", append([]string{"start"}, toStart...)...)
		b.WriteString(out)
		if err != nil {
			return b.String(), err
		}
	}
	if len(missing) > 0 {
		compose := findComposeFile(s.Dir)
		if compose == "" {
			return b.String(), fmt.Errorf("容器不存在：%s（目录 %s 下没有 compose 文件，无法自动创建）",
				strings.Join(missing, " "), orDash(s.Dir))
		}
		out, err := runCmd(s.Dir, 600*time.Second, "docker", "compose", "-f", compose, "up", "-d")
		b.WriteString(out)
		if err != nil {
			return b.String(), err
		}
	}
	return b.String(), nil
}

func stopService(s Service) (string, error) {
	switch s.Type {
	case "tmux":
		return stopTmuxService(s)
	case "process":
		return stopProcessService(s)
	}
	var names []string
	for _, c := range s.Containers {
		cs, err := inspectContainer(c)
		if err != nil {
			return "", err
		}
		if cs.Exists && cs.State == "running" {
			names = append(names, c)
		}
	}
	if len(names) == 0 {
		return "没有正在运行的容器，无需停止", nil
	}
	return runCmd("", 300*time.Second, "docker", append([]string{"stop"}, names...)...)
}

func startTmuxService(s Service) (string, error) {
	if s.TmuxSession != "" && tmuxHasSession(s.TmuxSession) {
		return "tmux 会话已存在：" + s.TmuxSession, nil
	}
	if p := strings.TrimSpace(s.StartScript); p != "" {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			out, err := runCmd(s.Dir, 600*time.Second, "sh", p)
			if err != nil {
				return out, err
			}
			if s.TmuxSession != "" && !tmuxHasSession(s.TmuxSession) {
				// 部分服务的启动脚本自己不建会话，这里不视为失败
				out += "\n（提示：启动脚本已执行，但 tmux 会话 " + s.TmuxSession + " 仍不存在）"
			}
			return out, nil
		}
		return "", fmt.Errorf("启动脚本不存在：%s", p)
	}
	cmdline := strings.TrimSpace(s.Command)
	note := ""
	if cmdline == "" {
		// 未配置启动命令时，按约定在项目目录里找一个启动脚本
		for _, name := range []string{"start.sh", "start0.sh", "run.sh"} {
			p := filepath.Join(s.Dir, name)
			if st, err := os.Stat(p); err == nil && !st.IsDir() {
				cmdline = "sh ./" + name
				note = "（自动识别启动脚本 ./" + name + "）"
				break
			}
		}
	}
	if cmdline == "" {
		return "", fmt.Errorf("服务 %s 未配置启动命令或启动脚本，且目录下没有 start.sh / run.sh", s.Key)
	}
	if s.TmuxSession == "" {
		return "", fmt.Errorf("服务 %s 未配置 tmux 会话名", s.Key)
	}
	args := []string{"new-session", "-d", "-s", s.TmuxSession}
	if s.Dir != "" {
		args = append(args, "-c", s.Dir)
	}
	args = append(args, cmdline)
	out, err := runCmd("", 60*time.Second, "tmux", args...)
	if err != nil {
		return out, err
	}
	out = "tmux 会话 " + s.TmuxSession + " 已创建，执行: " + cmdline + note + "\n" + out
	time.Sleep(1500 * time.Millisecond)
	if !tmuxHasSession(s.TmuxSession) {
		return out, fmt.Errorf("tmux 会话 %s 未能建立（启动命令可能立即退出）", s.TmuxSession)
	}
	return out, nil
}

func stopTmuxService(s Service) (string, error) {
	var b strings.Builder
	var errs []string

	if p := strings.TrimSpace(s.StopScript); p != "" {
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			out, err := runCmd(s.Dir, 300*time.Second, "sh", p)
			b.WriteString(out)
			if err != nil {
				errs = append(errs, err.Error())
			}
		} else {
			errs = append(errs, "停止脚本不存在: "+p)
		}
	}
	if s.TmuxSession != "" && tmuxHasSession(s.TmuxSession) {
		out, err := runCmd("", 30*time.Second, "tmux", "kill-session", "-t", s.TmuxSession)
		b.WriteString(out)
		if err != nil {
			errs = append(errs, err.Error())
		} else {
			b.WriteString("tmux 会话 " + s.TmuxSession + " 已结束\n")
		}
	} else if s.TmuxSession != "" {
		b.WriteString("tmux 会话 " + s.TmuxSession + " 本来就不存在\n")
	}

	if len(errs) > 0 {
		return b.String(), fmt.Errorf("%s", strings.Join(errs, "；"))
	}
	return b.String(), nil
}

// ---------- process 类型：单二进制 / 前台进程（tmux 会话托管 + 端口判活）----------

// resolveBinary 校验启动命令的可执行文件是否存在；相对路径按服务目录解析。
func resolveBinary(dir, cmdline string) (string, error) {
	fields := strings.Fields(cmdline)
	if len(fields) == 0 {
		return "", fmt.Errorf("启动命令为空")
	}
	bin := fields[0]
	if strings.Contains(bin, "/") {
		p := bin
		if !filepath.IsAbs(p) {
			p = filepath.Join(dir, p)
		}
		st, err := os.Stat(p)
		if err != nil {
			return p, fmt.Errorf("可执行文件不存在: %s", p)
		}
		if st.IsDir() || st.Mode()&0o111 == 0 {
			return p, fmt.Errorf("不是可执行文件: %s", p)
		}
		return p, nil
	}
	p, err := exec.LookPath(bin)
	if err != nil {
		return bin, fmt.Errorf("PATH 中找不到命令: %s", bin)
	}
	return p, nil
}

func startProcessService(s Service) (string, error) {
	if pid := listenerPID(s.LocalPort); pid > 0 {
		return fmt.Sprintf("已在运行（PID %d），无需启动", pid), nil
	}
	cmdline := strings.TrimSpace(s.Command)
	if cmdline == "" {
		return "", fmt.Errorf("服务 %s 未配置启动命令", s.Key)
	}
	if _, err := resolveBinary(s.Dir, cmdline); err != nil {
		return "", err
	}

	sess := processSessionName(s)
	var b strings.Builder
	if tmuxHasSession(sess) {
		// 会话残留（进程已退出）：先清掉再重建，避免 attach 到旧会话
		out, _ := runCmd("", 20*time.Second, "tmux", "kill-session", "-t", sess)
		b.WriteString("清理残留 tmux 会话 " + sess + "\n" + out)
	}

	logPath := strings.TrimSpace(s.LogFile)
	if logPath == "" {
		logPath = filepath.Join(os.TempDir(), s.Key+".log")
	}
	if !filepath.IsAbs(logPath) {
		logPath = filepath.Join(s.Dir, logPath)
	}
	_ = os.MkdirAll(filepath.Dir(logPath), 0o755)
	cmdWithLog := cmdline + " >> " + shellQuote(logPath) + " 2>&1"

	args := []string{"new-session", "-d", "-s", sess}
	if s.Dir != "" {
		args = append(args, "-c", s.Dir)
	}
	args = append(args, cmdWithLog)
	out, err := runCmd("", 60*time.Second, "tmux", args...)
	if err != nil {
		return b.String() + out, err
	}
	b.WriteString("tmux[" + sess + "] 已创建，执行: " + cmdline + "\n日志: " + logPath + "\n")

	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(500 * time.Millisecond)
		if pid := listenerPID(s.LocalPort); pid > 0 {
			b.WriteString(fmt.Sprintf("端口 %d 已监听，PID %d", s.LocalPort, pid))
			return b.String(), nil
		}
		if !tmuxHasSession(sess) {
			break
		}
	}

	// 启动失败：带上日志尾部，便于直接看出原因（端口占用、缺少 BPF 权限等）
	b.WriteString(fmt.Sprintf("端口 %d 未在 20s 内监听", s.LocalPort))
	if text, e := TailLog(logPath, 40); e == nil && strings.TrimSpace(text) != "" {
		b.WriteString("\n--- 日志尾部 ---\n" + text)
	}
	return b.String(), fmt.Errorf("启动后端口 %d 未监听，请查看日志 %s", s.LocalPort, logPath)
}

func stopProcessService(s Service) (string, error) {
	var b strings.Builder
	sess := processSessionName(s)
	if tmuxHasSession(sess) {
		out, err := runCmd("", 30*time.Second, "tmux", "kill-session", "-t", sess)
		b.WriteString(out)
		if err != nil {
			b.WriteString("[warn] 结束 tmux 会话失败: " + err.Error() + "\n")
		} else {
			b.WriteString("tmux 会话 " + sess + " 已结束\n")
		}
	}

	pid := listenerPID(s.LocalPort)
	if pid == 0 {
		if strings.TrimSpace(b.String()) == "" {
			return fmt.Sprintf("端口 %d 没有监听进程，服务本来就没在运行", s.LocalPort), nil
		}
		return b.String() + fmt.Sprintf("端口 %d 已释放", s.LocalPort), nil
	}

	if _, err := runCmd("", 15*time.Second, "kill", "-TERM", strconv.Itoa(pid)); err != nil {
		b.WriteString("[warn] SIGTERM 失败: " + err.Error() + "\n")
	}
	for i := 0; i < 16; i++ {
		time.Sleep(500 * time.Millisecond)
		if listenerPID(s.LocalPort) == 0 {
			b.WriteString(fmt.Sprintf("已发送 SIGTERM，进程 %d 已退出，端口 %d 释放", pid, s.LocalPort))
			return b.String(), nil
		}
	}
	if _, err := runCmd("", 15*time.Second, "kill", "-KILL", strconv.Itoa(pid)); err != nil {
		b.WriteString("[warn] SIGKILL 失败: " + err.Error() + "\n")
	}
	time.Sleep(500 * time.Millisecond)
	if listenerPID(s.LocalPort) == 0 {
		b.WriteString(fmt.Sprintf("进程 %d 未响应 SIGTERM，已 SIGKILL 并释放端口 %d", pid, s.LocalPort))
		return b.String(), nil
	}
	return b.String(), fmt.Errorf("进程 %d 仍在监听端口 %d，停止失败", pid, s.LocalPort)
}
