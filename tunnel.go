package main

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// 公网子域名真正落地需要三件事，缺一不可：
//   1) Cloudflare DNS: <sub>.<baseDomain> CNAME → <tunnelId>.cfargotunnel.com（代理开启）
//   2) 隧道 ingress: cloudflared 配置里有 hostname 对应规则，回源到本地端口
//   3) 隧道进程加载了这份配置（容器模式需要把配置送进容器并重启）
// 以前只写 *_PUBLIC_URL 环境变量，所以界面里配了子域名也永远访问不通。

const (
	cfManagedBegin = "  # >>> startAllSs-admin managed: 公网 ingress（自动生成，勿手改） >>>"
	cfManagedEnd   = "  # <<< startAllSs-admin managed <<<"
	cfCatchAll     = "  - service: http_status:404"
)

type publicTarget struct {
	Key       string
	Name      string
	FQDN      string
	Service   string // 回源地址
	Extra     string // originRequest 附加行
	HealthURL string
}

// publicTargets 由当前配置推导出所有需要公网回源的子域名。
func (c *Config) publicTargets() []publicTarget {
	base := strings.TrimSpace(c.Global.BaseDomain)
	var out []publicTarget
	for _, s := range c.Services {
		if !s.Enabled {
			continue
		}
		for _, p := range s.Publics {
			sub := strings.TrimSpace(p.Subdomain)
			if sub == "" || s.LocalPort <= 0 {
				continue
			}
			sub = strings.TrimSuffix(sub, "."+base)
			fqdn := sub
			if base != "" && !strings.HasSuffix(sub, "."+base) {
				fqdn = sub + "." + base
			}
			scheme := schemeOf(s)
			t := publicTarget{
				Key:     s.Key,
				Name:    s.Name,
				FQDN:    fqdn,
				Service: fmt.Sprintf("%s://host.docker.internal:%d", scheme, s.LocalPort),
			}
			switch scheme {
			case "https":
				// 自签证书服务（chat / qs）：不校验上游证书
				t.Extra = "\n      noTLSVerify: true"
			case "tcp":
				// 任意 TCP（如 cloudflared access tcp 回连）：不能带 HTTP 专属的
				// originRequest（httpHostHeader），探活也不走 https。
			default:
				t.Extra = "\n      httpHostHeader: " + fqdn
			}
			if scheme != "tcp" {
				t.HealthURL = "https://" + fqdn + "/"
			}
			out = append(out, t)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].FQDN < out[j].FQDN })
	return out
}

func schemeOf(s Service) string {
	switch strings.ToLower(strings.TrimSpace(s.LocalScheme)) {
	case "https":
		return "https"
	case "tcp":
		return "tcp"
	}
	return "http"
}

// renderIngressRules 生成 ingress 规则文本（不含管理块标记）。
func renderIngressRules(targets []publicTarget) string {
	var b strings.Builder
	for _, t := range targets {
		b.WriteString("  # " + t.Name + " (" + t.Key + ") · " + t.FQDN + "\n")
		b.WriteString("  - hostname: " + t.FQDN + "\n")
		b.WriteString("    service: " + t.Service + "\n")
		if strings.HasPrefix(t.Service, "tcp://") {
			// TCP 源站（cloudflared access tcp）不需要 originRequest
			continue
		}
		b.WriteString("    originRequest:\n")
		b.WriteString("      connectTimeout: 30s" + t.Extra + "\n")
	}
	return b.String()
}

var hostnameRe = regexp.MustCompile(`(?m)^\s*-?\s*hostname:\s*([^\s#]+)\s*`)

// syncTunnelConfig 把公网子域名写进 cloudflared 配置：
//   - 手写的规则一律保留（www / aitag / tv 等历史规则不受影响）；
//   - 只补「配置里有子域名、但文件里没有对应 hostname」的规则，统一放进 managed 块；
//   - 子域名被删掉后，managed 块里的旧规则自动消失。
//
// 返回 (配置是否变化, 变更说明)。
func syncTunnelConfig(cfg Config) (bool, string, error) {
	path := cfg.Global.CfConfig
	if strings.TrimSpace(path) == "" {
		return false, "", fmt.Errorf("未配置隧道配置文件路径（全局 → 隧道相关 → CF_CONFIG）")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return false, "", fmt.Errorf("读取隧道配置失败: %w", err)
	}
	text := string(raw)

	// 1) 去掉旧 managed 块，得到「手写部分」
	//    按整行切掉（含标记行自己的换行），否则每跑一次应用就会多留一个空行。
	base := text
	if i := strings.Index(base, cfManagedBegin); i >= 0 {
		lineStart := strings.LastIndex(base[:i], "\n") + 1
		if j := strings.Index(base[lineStart:], cfManagedEnd); j >= 0 {
			cutEnd := lineStart + j + len(cfManagedEnd)
			if cutEnd < len(base) && base[cutEnd] == '\n' {
				cutEnd++
			}
			base = base[:lineStart] + base[cutEnd:]
		}
	}
	base = strings.TrimRight(base, "\n") + "\n"

	manual := map[string]bool{}
	for _, m := range hostnameRe.FindAllStringSubmatch(base, -1) {
		manual[strings.ToLower(strings.TrimSpace(m[1]))] = true
	}

	// 2) 只挑手写部分没有的 hostname
	var managed []publicTarget
	for _, t := range cfg.publicTargets() {
		if manual[strings.ToLower(t.FQDN)] {
			continue
		}
		managed = append(managed, t)
	}
	if len(managed) == 0 && !strings.Contains(text, cfManagedBegin) {
		return false, "", nil
	}

	// 3) 插入管理块（放在 catch-all 之前）
	block := ""
	if len(managed) > 0 {
		block = cfManagedBegin + "\n" + renderIngressRules(managed) + cfManagedEnd + "\n"
	}
	var out string
	if strings.Contains(base, cfCatchAll) {
		idx := strings.LastIndex(base, cfCatchAll)
		out = base[:idx] + block + base[idx:]
	} else {
		if !strings.HasSuffix(base, "\n") {
			base += "\n"
		}
		out = base + block
	}

	if out == text {
		return false, "", nil
	}
	if err := os.WriteFile(path, []byte(out), 0o644); err != nil {
		return false, "", fmt.Errorf("写入隧道配置失败: %w", err)
	}
	names := make([]string, 0, len(managed))
	for _, t := range managed {
		names = append(names, t.FQDN)
	}
	msg := "隧道 ingress 已更新"
	if len(names) > 0 {
		msg += "（新增/维护: " + strings.Join(names, ", ") + "）"
	}
	return true, msg, nil
}

// reloadTunnel 让 cloudflared 加载新配置：容器模式送进容器并重启，主机模式重启进程。
func reloadTunnel(cfg Config) (string, error) {
	path := cfg.Global.CfConfig
	if strings.EqualFold(cfg.Global.CfMode, "host") {
		if pid, ok := readPIDFile(cfg.Global.CfPidFile); ok {
			_ = runKill(pid)
			time.Sleep(500 * time.Millisecond)
		}
		bin, err := lookPath("cloudflared")
		if err != nil {
			return "", fmt.Errorf("主机模式需要 cloudflared 命令: %w", err)
		}
		if err := startBackground(bin, "--config", path, "tunnel", "--protocol", "http2", "run"); err != nil {
			return "", fmt.Errorf("启动主机 cloudflared 失败: %w", err)
		}
		return "已重启主机 cloudflared 进程", nil
	}

	ct := cfg.Global.CfContainer
	if ct == "" {
		ct = "51pwn-cloudflared"
	}
	// 容器里 /etc/cloudflared/config.yml 是镜像内烘焙的，没有 bind mount，
	// 所以必须 docker cp 进去，再重启让它重读。
	if out, err := runCmd("", 20*time.Second, "docker", "inspect", "-f", "{{.State.Status}}", ct); err != nil {
		return "", fmt.Errorf("cloudflared 容器 %s 不可用: %s", ct, strings.TrimSpace(out))
	}
	dst := ct + ":/etc/cloudflared/config.yml"
	if _, err := runCmd("", 20*time.Second, "docker", "cp", path, dst); err != nil {
		return "", fmt.Errorf("配置送入容器失败: %w", err)
	}
	if _, err := runCmd("", 60*time.Second, "docker", "restart", ct); err != nil {
		return "", fmt.Errorf("重启 cloudflared 容器失败: %w", err)
	}
	return "配置已送入 " + ct + " 并重启", nil
}

// ---------- DNS ----------

type cfCert struct {
	ZoneID   string `json:"zoneID"`
	Account  string `json:"accountID"`
	APIToken string `json:"apiToken"`
}

func readCfCert(cfg Config) (cfCert, error) {
	var c cfCert
	p := filepath.Join(filepath.Dir(cfg.Global.CfConfig), "cert.pem")
	raw, err := os.ReadFile(p)
	if err != nil {
		return c, fmt.Errorf("读取 %s 失败: %w", p, err)
	}
	var b64 strings.Builder
	for _, line := range strings.Split(string(raw), "\n") {
		if strings.HasPrefix(line, "-----") {
			continue
		}
		b64.WriteString(strings.TrimSpace(line))
	}
	s := b64.String()
	data, err := base64.StdEncoding.DecodeString(s + strings.Repeat("=", (4-len(s)%4)%4))
	if err != nil {
		return c, fmt.Errorf("解析 cert.pem 失败: %w", err)
	}
	if err := json.Unmarshal(data, &c); err != nil {
		return c, fmt.Errorf("解析 cert.pem JSON 失败: %w", err)
	}
	if c.APIToken == "" || c.ZoneID == "" {
		return c, fmt.Errorf("cert.pem 缺少 apiToken/zoneID")
	}
	return c, nil
}

type cfDNSRecord struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Name    string `json:"name"`
	Content string `json:"content"`
	Proxied bool   `json:"proxied"`
}

func cfAPICall(cert cfCert, method, path string, body any) ([]byte, error) {
	var reader io.Reader
	if body != nil {
		buf, _ := json.Marshal(body)
		reader = strings.NewReader(string(buf))
	}
	req, err := http.NewRequest(method, "https://api.cloudflare.com/client/v4"+path, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+cert.APIToken)
	req.Header.Set("Content-Type", "application/json")
	cl := &http.Client{Timeout: 15 * time.Second}
	resp, err := cl.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return data, fmt.Errorf("Cloudflare API %s %s 返回 %d: %s", method, path, resp.StatusCode, truncate(string(data), 300))
	}
	return data, nil
}

// ensureDNS 确保 <fqdn> 有指向隧道的 CNAME（代理开启）。
// 返回 (是否需要变更过, 说明)。
func ensureDNS(cfg Config, fqdn string) (bool, string, error) {
	cert, err := readCfCert(cfg)
	if err != nil {
		return false, "", err
	}
	target := cfg.Global.TunnelId + ".cfargotunnel.com"
	if strings.TrimSpace(cfg.Global.TunnelId) == "" {
		return false, "", fmt.Errorf("未配置 TUNNEL_ID")
	}

	data, err := cfAPICall(cert, http.MethodGet,
		fmt.Sprintf("/zones/%s/dns_records?name=%s", cert.ZoneID, fqdn), nil)
	if err != nil {
		return false, "", err
	}
	var resp struct {
		Result []cfDNSRecord `json:"result"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return false, "", fmt.Errorf("解析 DNS 列表失败: %w", err)
	}

	// 完全匹配的记录优先用；没有的话新建
	for _, r := range resp.Result {
		if !strings.EqualFold(r.Name, fqdn) {
			continue
		}
		if r.Type == "CNAME" && strings.EqualFold(r.Content, target) && r.Proxied {
			return false, "DNS 已就绪: " + fqdn + " → " + target, nil
		}
		if r.Type != "CNAME" || !strings.EqualFold(r.Content, target) {
			// 指向别处（例如通配符继承下来的 A/AAAA）→ 改写成隧道 CNAME
			body := map[string]any{
				"type": "CNAME", "name": fqdn, "content": target,
				"proxied": true, "ttl": 1,
				"comment": "startAllSs-admin 自动维护",
			}
			if _, err := cfAPICall(cert, http.MethodPut, "/zones/"+cert.ZoneID+"/dns_records/"+r.ID, body); err != nil {
				return false, "", fmt.Errorf("更新 DNS 记录失败: %w", err)
			}
			return true, "DNS 记录已改写: " + fqdn + " → " + target, nil
		}
	}

	body := map[string]any{
		"type": "CNAME", "name": fqdn, "content": target,
		"proxied": true, "ttl": 1,
		"comment": "startAllSs-admin 自动维护",
	}
	if _, err := cfAPICall(cert, http.MethodPost, "/zones/"+cert.ZoneID+"/dns_records", body); err != nil {
		return false, "", fmt.Errorf("创建 DNS 记录失败: %w", err)
	}
	return true, "DNS 记录已创建: " + fqdn + " → " + target, nil
}

// syncDNSCLIFallback 在 cert.pem 不可用/无权限时用 cloudflared 自带命令兜底。
func syncDNSCLIFallback(cfg Config, fqdn string) (string, error) {
	bin, err := lookPath("cloudflared")
	if err != nil {
		return "", fmt.Errorf("找不到 cloudflared，无法创建 DNS: %w", err)
	}
	out, err := runCmd("", 60*time.Second, bin, "tunnel", "route", "dns", "-o", cfg.Global.TunnelId, fqdn)
	if err != nil {
		return "", err
	}
	return "cloudflared route dns: " + truncate(strings.TrimSpace(out), 160), nil
}

// SyncPublicAccess 应用配置时同步公网入口（ingress + 进程重载 + DNS）。
// 任一步失败只做告警，不影响 startAllSs.config 的落地。
func SyncPublicAccess(cfg Config) (string, error) {
	var logs []string
	var firstErr error
	add := func(s string) { logs = append(logs, s) }

	changed, msg, err := syncTunnelConfig(cfg)
	if err != nil {
		add("隧道 ingress: " + err.Error())
		return strings.Join(logs, "\n"), err
	}
	if changed {
		add(msg)
		if rl, err := reloadTunnel(cfg); err != nil {
			add("隧道重载失败: " + err.Error())
			firstErr = err
		} else {
			add(rl)
		}
	} else {
		add("隧道 ingress: 无变化")
	}

	for _, t := range cfg.publicTargets() {
		ch, m, err := ensureDNS(cfg, t.FQDN)
		if err != nil {
			if rl, e2 := syncDNSCLIFallback(cfg, t.FQDN); e2 == nil {
				add(rl)
				_ = ch
				continue
			}
			add("DNS " + t.FQDN + ": " + err.Error())
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		add(m)
	}
	return strings.Join(logs, "\n"), firstErr
}

// ---------- 小工具 ----------

func readPIDFile(path string) (int, bool) {
	if strings.TrimSpace(path) == "" {
		return 0, false
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		return 0, false
	}
	return pid, true
}

func runKill(pid int) error {
	return syscall.Kill(pid, syscall.SIGTERM)
}

func lookPath(name string) (string, error) { return exec.LookPath(name) }

func startBackground(bin string, args ...string) error {
	logPath := "/tmp/cloudflared.tunnel.out.log"
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		f = nil
	}
	cmd := exec.Command(bin, args...)
	cmd.Stdout = f
	cmd.Stderr = f
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	return cmd.Process.Release()
}
