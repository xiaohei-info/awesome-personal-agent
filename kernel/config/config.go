// Package config 解析 APA_HOME、数据目录布局和 config.yaml（solution-design §16.2、§17.4、§7.7）。
package config

import (
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	EnvHome    = "APA_HOME"
	day        = 24 * time.Hour
	configFile = "config.yaml"
)

// Config 是 config.yaml 的运行配置；缺省值见 Default。
type Config struct {
	Listen               string        // 监听地址 host:port
	MaxSubprocesses      int           // 长时运行（task、background）额度
	MaxShortSubprocesses int           // 短任务（source、transform、reader）额度
	MaxSourceOutput      int           // 来源、转换脚本单次 stdout 的总上限（字节）
	MaxSourceEvent       int           // 单条来源事件原文的上限（字节），超过整条拒收（§6.10）
	MaxWebhookBody       int           // webhook 请求体的上限（字节）（§9.5）
	IngestRetention      time.Duration // Ingest 请求体保留期
	RunRetention         time.Duration // 运行目录保留期
	// 投递：无人领取多久转 fallback_web，以及失败后的逐次退避（§6.9）。
	DeliveryUnclaimedAfter time.Duration
	DeliveryBackoff        []time.Duration
	// ChainDepthThreshold 是链路深度阈值：超过只记录不派发（§14.9）。
	ChainDepthThreshold int
	// GuidelineDraftExecutor 是缺规范且本机无检出时受托起草的执行者 id（§12.6）；空表示未配置，起草事项转 needs_input。
	GuidelineDraftExecutor string
	// UnjudgedRejudgeWindow 是未判定积压自动重判的年龄窗口（§9.3）：更早的转 expired。0 表示关闭，既不重判也不转 expired。
	UnjudgedRejudgeWindow time.Duration
	// PublicURL 是本人访问 Web 的外部地址，必须是 https；监听非本机地址时必须配置（§14.13）。空表示未配置。
	PublicURL string
	// BacklogReleasePerDay 是积压放开重判时每天最多进入建议流的条数，0 不限（§9.3）。
	BacklogReleasePerDay int
	// JudgmentRetention 是判断记录的保留期，0 不清理（§6.16）。
	JudgmentRetention time.Duration
	// DelegationStallAfter 是委派给执行者的事项多久没有回执就进健康视图（§15.2）。
	DelegationStallAfter time.Duration
	// RunSilentAfter is the fallback silence threshold for highlighting possibly stuck runs when policy does not override it (§13.6).
	RunSilentAfter time.Duration
	// RunRetryBackoff 是执行者暂时连不上（声明的 exit_codes.unreachable）时的逐次退避：第 n 次连不上后等第 n 项再试，
	// 用完仍连不上记 interrupted（§7.7、§13.6）。表长即次数上限。
	RunRetryBackoff []time.Duration
	// RerunInterrupted 为真时，委派即开工的运行被中断后由内核自动重跑一次（同一事项、同一执行者）；默认关（§13.6）。
	RerunInterrupted bool
	// DispatchCheckInterval 是宿主自己派出的在跟派活多久按声明的 headless.check 核对一次还在不在跑（§6.17）。
	DispatchCheckInterval time.Duration
	// Language 是部署语言 en 或 zh（默认 en）：通知、简报、注入与内置提示词用哪种语言（§16.2）。Web 界面语言另选。
	Language string
	// ICSAllowCIDRs 是订阅日历拉取程序额外放行的网段（ics_allow_cidrs，逗号分隔）：本机 DNS 把域名解析到这些段（如 fake-ip）
	// 或日历在内网时用。默认空，只连公网（附录 D.9）。
	ICSAllowCIDRs []netip.Prefix
}

// Default 返回设计规定的默认值：额度 4/2，来源输出上限 32MB，Ingest 30 天，运行目录 7 天，
// 投递无人领取 30 分钟、失败退避 1/3/7/15/30 分钟，链路深度阈值 8。
// 监听地址设计未规定，默认只绑本机回环，跨设备访问需显式改配置。
func Default() Config {
	return Config{
		Listen:               "127.0.0.1:7777",
		MaxSubprocesses:      4,
		MaxShortSubprocesses: 2,
		MaxSourceOutput:      32 << 20,
		MaxSourceEvent:       16 << 20,
		MaxWebhookBody:       1 << 20, // 此前写死的值
		IngestRetention:      30 * day,
		RunRetention:         7 * day,

		DeliveryUnclaimedAfter: 30 * time.Minute,
		DeliveryBackoff:        []time.Duration{time.Minute, 3 * time.Minute, 7 * time.Minute, 15 * time.Minute, 30 * time.Minute},
		ChainDepthThreshold:    8,
		Language:               "en",
		UnjudgedRejudgeWindow:  7 * day,
		BacklogReleasePerDay:   40,
		JudgmentRetention:      180 * day,
		DelegationStallAfter:   day,
		RunSilentAfter:         15 * time.Minute,
		DispatchCheckInterval:  5 * time.Minute,
		RunRetryBackoff: []time.Duration{15 * time.Second, 30 * time.Second, time.Minute, 2 * time.Minute, 4 * time.Minute,
			5 * time.Minute, 5 * time.Minute, 5 * time.Minute},
	}
}

// Layout 是 <APA_HOME> 下的固定布局。
type Layout struct {
	Home, Config, Ledger, Blobs, Packs, Sources, Runs, Logs string
	// WebhookKeys 保管 HMAC 方案的 webhook 接收密钥明文（§14.2），每个来源一个文件。
	WebhookKeys string
	// HostSources 与 HostDeclarations 是本人在主机上写的登记（§14.12）；apa serve 启动时读取，不存在就跳过。
	HostSources, HostDeclarations string
}

func LayoutOf(home string) Layout {
	j := func(n string) string { return filepath.Join(home, n) }
	return Layout{Home: home, Config: j(configFile), Ledger: j("ledger.db"), Blobs: j("blobs"),
		Packs: j("packs"), Sources: j("sources"), Runs: j("runs"),
		Logs: j("logs"), WebhookKeys: j("webhook-keys"),
		HostSources: j("sources.json"), HostDeclarations: j("declarations")}
}

func (l Layout) PackDir(name string) string { return filepath.Join(l.Packs, name) }
func (l Layout) SourceDir(id string) string { return filepath.Join(l.Sources, id) }
func (l Layout) RunDir(id string) string    { return filepath.Join(l.Runs, id) }

// Ensure 幂等地建立目录；sources/、webhook-keys/ 含凭据，权限 0700。
func (l Layout) Ensure() error {
	dirs := []struct {
		path string
		mode os.FileMode
	}{{l.Home, 0o755}, {l.Blobs, 0o755}, {l.Packs, 0o755}, {l.Runs, 0o755}, {l.Logs, 0o755},
		{l.Sources, 0o700}, {l.WebhookKeys, 0o700}}
	for _, d := range dirs {
		if err := os.MkdirAll(d.path, d.mode); err != nil {
			return err
		}
		if d.mode == 0o700 { // MkdirAll 受 umask 影响，凭据目录显式收紧
			if err := os.Chmod(d.path, d.mode); err != nil {
				return err
			}
		}
	}
	return nil
}

// ResolveHome 取 APA_HOME，未设置时用 <userHome>/.apa。getenv 与 userHome 由调用方注入。
func ResolveHome(getenv func(string) string, userHome string) (string, error) {
	if h := getenv(EnvHome); h != "" {
		if !filepath.IsAbs(h) {
			return "", fmt.Errorf("%s must be an absolute path: %q", EnvHome, h)
		}
		return filepath.Clean(h), nil
	}
	if userHome == "" {
		return "", errors.New("APA_HOME is not set and the user home directory is unknown")
	}
	return filepath.Join(userHome, ".apa"), nil
}

// Runtime 是内核和 CLI 启动时需要的全部目录与配置。
type Runtime struct {
	Layout Layout
	Config Config
}

// Open 解析 APA_HOME、建立目录并读取 config.yaml。
func Open(getenv func(string) string, userHome string) (Runtime, error) {
	home, err := ResolveHome(getenv, userHome)
	if err != nil {
		return Runtime{}, err
	}
	l := LayoutOf(home)
	if err := l.Ensure(); err != nil {
		return Runtime{}, err
	}
	c, err := Load(l.Config)
	if err != nil {
		return Runtime{}, err
	}
	return Runtime{l, c}, nil
}

// Load 读取 config.yaml：文件不存在用默认值，其余读取或校验错误原样返回，不静默降级。
// 只支持顶层 `key: value` 标量（够用的 YAML 子集，未知键报错）。
func Load(path string) (Config, error) {
	c := Default()
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return c, nil
	}
	if err != nil {
		return Config{}, err
	}
	seen := map[string]bool{}
	for i, raw := range strings.Split(string(data), "\n") {
		if err := apply(&c, seen, raw); err != nil {
			return Config{}, fmt.Errorf("%s:%d: %w", filepath.Base(path), i+1, err)
		}
	}
	if c.MaxSourceEvent >= c.MaxSourceOutput { // 单条事件放不进一次拉取的输出，上限就没有意义（§16.2）
		return Config{}, fmt.Errorf("%s: max_source_event_mb (%d) must be less than max_source_output_mb (%d)", filepath.Base(path), c.MaxSourceEvent>>20, c.MaxSourceOutput>>20)
	}
	return c, nil
}

func apply(c *Config, seen map[string]bool, raw string) error {
	line := strings.TrimRight(raw, " \t\r")
	if t := strings.TrimSpace(line); t == "" || t[0] == '#' {
		return nil
	}
	if line[0] == ' ' || line[0] == '\t' {
		return errors.New("nesting or indentation is not supported")
	}
	k, v, ok := strings.Cut(line, ":")
	if !ok {
		return errors.New("expected key: value")
	}
	k = strings.TrimSpace(k)
	if seen[k] {
		return fmt.Errorf("duplicate key %q", k)
	}
	seen[k] = true
	v, err := scalar(v)
	if err != nil {
		return err
	}
	switch k {
	case "listen":
		if err := checkListen(v); err != nil {
			return err
		}
		c.Listen = v
	case "max_subprocesses":
		return positive(k, v, &c.MaxSubprocesses)
	case "max_short_subprocesses":
		return positive(k, v, &c.MaxShortSubprocesses)
	case "max_source_output_mb":
		var mb int
		if err := positive(k, v, &mb); err != nil {
			return err
		}
		c.MaxSourceOutput = mb << 20
	case "max_source_event_mb":
		return megabytes(k, v, 64, &c.MaxSourceEvent)
	case "max_webhook_body_mb":
		return megabytes(k, v, 32, &c.MaxWebhookBody)
	case "ingest_retention_days":
		return days(k, v, &c.IngestRetention)
	case "run_retention_days":
		return days(k, v, &c.RunRetention)
	case "delivery_unclaimed_after":
		return duration(k, v, &c.DeliveryUnclaimedAfter)
	case "delivery_backoff": // 逗号分隔的时长表，第 n 次失败后等第 n 项
		return backoff(k, v, &c.DeliveryBackoff)
	case "run_retry_backoff": // 同上；第 n 次连不上后等第 n 项，表长即次数上限
		return backoff(k, v, &c.RunRetryBackoff)
	case "rerun_interrupted":
		switch v {
		case "true", "false":
			c.RerunInterrupted = v == "true"
		default:
			return fmt.Errorf("%s must be true or false: %q", k, v)
		}
	case "unjudged_rejudge_days": // 0 关闭自动重判与到期
		n, err := nonNegative(k, v)
		c.UnjudgedRejudgeWindow = time.Duration(n) * day
		return err
	case "backlog_release_per_day": // 0 不限
		n, err := nonNegative(k, v)
		c.BacklogReleasePerDay = n
		return err
	case "judgment_retention_days": // 0 不清理
		n, err := nonNegative(k, v)
		c.JudgmentRetention = time.Duration(n) * day
		return err
	case "delegation_stall_after":
		return duration(k, v, &c.DelegationStallAfter)
	case "run_silent_after":
		var d time.Duration
		if err := duration(k, v, &d); err != nil {
			return err
		}
		if d < 5*time.Minute || d > 4*time.Hour {
			return fmt.Errorf("%s must be between 5m and 4h: %q", k, v)
		}
		c.RunSilentAfter = d
	case "dispatch_check_interval":
		return duration(k, v, &c.DispatchCheckInterval)
	case "chain_depth_threshold":
		return positive(k, v, &c.ChainDepthThreshold)
	case "guideline_draft_executor":
		if v == "" {
			return fmt.Errorf("%s must not be empty; delete the line to leave it unset", k)
		}
		c.GuidelineDraftExecutor = v
	case "language":
		if v != "en" && v != "zh" {
			return fmt.Errorf("language must be en or zh: %q", v)
		}
		c.Language = v
	case "ics_allow_cidrs":
		var ps []netip.Prefix
		for _, part := range strings.Split(v, ",") {
			p, err := netip.ParsePrefix(strings.TrimSpace(part))
			if err != nil {
				return fmt.Errorf("%s must be comma-separated CIDR ranges such as 198.18.0.0/15: %q", k, part)
			}
			ps = append(ps, p.Masked())
		}
		c.ICSAllowCIDRs = ps
	case "public_url":
		if err := checkPublicURL(v); err != nil {
			return err
		}
		c.PublicURL = v
	default:
		return fmt.Errorf("unknown config key %q", k)
	}
	return nil
}

func backoff(k, v string, out *[]time.Duration) error {
	var bo []time.Duration
	for _, part := range strings.Split(v, ",") {
		var d time.Duration
		if err := duration(k, strings.TrimSpace(part), &d); err != nil {
			return err
		}
		bo = append(bo, d)
	}
	*out = bo
	return nil
}

// scalar 去掉行内注释与成对引号。
func scalar(v string) (string, error) {
	v = strings.TrimSpace(v)
	if v != "" && (v[0] == '"' || v[0] == '\'') {
		end := strings.IndexByte(v[1:], v[0])
		if end < 0 {
			return "", errors.New("unclosed quote")
		}
		if rest := strings.TrimSpace(v[end+2:]); rest != "" && rest[0] != '#' {
			return "", errors.New("extra content after the quote")
		}
		return v[1 : end+1], nil
	}
	if i := strings.Index(v, " #"); i >= 0 {
		v = v[:i]
	}
	return strings.TrimSpace(v), nil
}

func checkPublicURL(v string) error {
	u, err := url.Parse(v)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("public_url must be an https address (https://host[:port]): %q", v)
	}
	return nil
}

// CheckExposure 校验暴露面（§14.13）：监听非本机地址而没有 https 的 public_url 时返回错误，apa serve 据此拒绝启动。
func (c Config) CheckExposure() error {
	if c.PublicURL == "" && !isLocalListen(c.Listen) {
		return fmt.Errorf("listen %s is not a local address; set an https public_url in config.yaml", c.Listen)
	}
	return nil
}

// isLocalListen：host 是回环 IP 或 localhost 才算本机；空 host、0.0.0.0、:: 绑定全部网卡，不算。
func isLocalListen(listen string) bool {
	i := strings.LastIndexByte(listen, ':')
	if i < 0 {
		return false
	}
	host := strings.Trim(listen[:i], "[]")
	if host == "localhost" {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.IsLoopback()
}

func checkListen(v string) error {
	i := strings.LastIndexByte(v, ':')
	if i < 0 {
		return fmt.Errorf("listen must be host:port: %q", v)
	}
	if p, err := strconv.Atoi(v[i+1:]); err != nil || p < 1 || p > 65535 {
		return fmt.Errorf("invalid listen port: %q", v)
	}
	return nil
}

func positive(k, v string, dst *int) error {
	n, err := strconv.Atoi(v)
	if err != nil || n < 1 {
		return fmt.Errorf("%s must be a positive integer: %q", k, v)
	}
	*dst = n
	return nil
}

// megabytes 解析 1 到 max 的整数兆字节数，写入 dst（字节）。
func megabytes(k, v string, max int, dst *int) error {
	var mb int
	if err := positive(k, v, &mb); err != nil {
		return err
	}
	if mb > max {
		return fmt.Errorf("%s must not exceed %d: %q", k, max, v)
	}
	*dst = mb << 20
	return nil
}

func nonNegative(k, v string) (int, error) {
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("%s must be a non-negative integer: %q", k, v)
	}
	return n, nil
}

func days(k, v string, dst *time.Duration) error {
	var n int
	if err := positive(k, v, &n); err != nil {
		return err
	}
	*dst = time.Duration(n) * day
	return nil
}

// duration 解析 Go 时长写法（30m、90s），必须为正。
func duration(k, v string, dst *time.Duration) error {
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return fmt.Errorf("%s must be a positive duration (such as 30m, 90s): %q", k, v)
	}
	*dst = d
	return nil
}
