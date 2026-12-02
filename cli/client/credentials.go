package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/config"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
)

const (
	credentialsFile = "credentials.json" // the default login
	keysDir         = "keys"             // named keys: keys/<name>.json
)

// Credentials 是 CLI 调内核所需的地址与 token。Agent 是 `apa login` 保存时内核认出的所属 Agent（GET /whoami），只用于提示与
// `apa doctor` 的核对，不参与认证；nil 表示保存时没有记（旧文件或测试写的文件），"" 表示这把钥匙不属于任何 Agent。
type Credentials struct {
	URL   string  `json:"url"`
	Token string  `json:"token"`
	Agent *string `json:"agent,omitempty"`
}

// keyName is the shape of a key name (an Agent or declaration name such as hermes or team-review).
var keyName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@-]{0,127}$`)

// KeySource tells which key file one invocation uses and why (§17.4). Exactly one source applies, in this order:
// the global --as, then APA_AGENT, then the default login. Nothing is merged and nothing falls back.
type KeySource struct {
	Source string `json:"source"` // "--as", "APA_AGENT" or "login"
	Name   string `json:"name"`   // empty for the default login
	File   string `json:"file"`
}

func (c *Ctx) home() (string, error) {
	home, err := config.ResolveHome(c.Env.Getenv, c.Env.UserHome)
	if err != nil {
		return "", usage("cannot locate the APA home directory", "set APA_HOME to an absolute path")
	}
	return home, nil
}

// keyFile is the file for a key name; "" is the default login.
func (c *Ctx) keyFile(name string) (string, error) {
	home, err := c.home()
	if err != nil {
		return "", err
	}
	if name == "" {
		return filepath.Join(home, credentialsFile), nil
	}
	if !keyName.MatchString(name) {
		return "", usage("invalid key name "+name, "a key name is letters, digits and . _ @ - (at most 128), e.g. hermes")
	}
	return filepath.Join(home, keysDir, name+".json"), nil
}

// Key reports which key file this invocation uses.
func (c *Ctx) Key() (KeySource, error) {
	ks := KeySource{Source: "login"}
	switch {
	case c.as != "":
		ks.Source, ks.Name = "--as", c.as
	case c.Env.Getenv(EnvAgent) != "":
		ks.Source, ks.Name = EnvAgent, c.Env.Getenv(EnvAgent)
	}
	f, err := c.keyFile(ks.Name)
	ks.File = f
	return ks, err
}

// Credentials reads the one selected key file (§11.5, §17.4). A missing, unreadable or incomplete file is unauthenticated (exit 3);
// the CLI never tries another file.
func (c *Ctx) Credentials() (Credentials, error) {
	if c.creds != nil {
		return *c.creds, nil
	}
	ks, err := c.Key()
	if err != nil {
		return Credentials{}, err
	}
	login := "run `apa login --url <url> --token -`"
	if ks.Name != "" {
		login = "run `apa login --as " + ks.Name + " --url <url> --token -`"
	}
	b, err := os.ReadFile(ks.File)
	var cr Credentials
	switch {
	case errors.Is(err, os.ErrNotExist):
		return cr, domain.NewError(domain.CodeUnauthenticated, "no saved key "+keyLabel(ks), login+"; the CLI does not fall back to another key")
	case err != nil:
		return cr, domain.NewError(domain.CodeUnauthenticated, "the saved key "+keyLabel(ks)+" cannot be read", "check permissions of the APA home directory, or "+login)
	case json.Unmarshal(b, &cr) != nil || cr.URL == "" || cr.Token == "":
		return cr, domain.NewError(domain.CodeUnauthenticated, "the saved key "+keyLabel(ks)+" is corrupt or incomplete", login+" again")
	}
	if ks.Source == "login" {
		c.warnDefaultLogin(ks, cr)
	}
	c.creds = &cr
	return cr, nil
}

// warnDefaultLogin 在没有 --as、也没有 APA_AGENT 而落到默认登录时，于 stderr 写一行警告，说明这次实际用的是谁的钥匙：
// 默认登录记着所属 Agent 时点名它（账本会把这次写入记在它名下）；没记、而本机另有按名字保存的钥匙时，列出这些名字，
// 提示显式选择。默认登录不属于任何 Agent 时不提示。只提示，不改变选择（§17.4）。
func (c *Ctx) warnDefaultLogin(ks KeySource, cr Credentials) {
	others := c.namedKeys()
	hint := "pass --as <name> or set APA_AGENT=<name> to act as a specific Agent"
	if len(others) > 0 {
		hint += " (keys saved on this host: " + strings.Join(others, ", ") + ")"
	}
	var msg string
	switch {
	case cr.Agent != nil && *cr.Agent != "":
		msg = fmt.Sprintf("no --as or APA_AGENT is given, so this command uses the default login %s, which is Agent %q's key and is recorded as that Agent; %s", ks.File, *cr.Agent, hint)
	case cr.Agent == nil && len(others) > 0:
		msg = fmt.Sprintf("no --as or APA_AGENT is given, so this command uses the default login %s, whose Agent is not recorded (run `apa login` again to record it); %s", ks.File, hint)
	default:
		return
	}
	fmt.Fprintln(c.Env.Stderr, "apa: warning: "+msg)
}

// namedKeys 是 <APA_HOME>/keys 下保存的钥匙名（按名排序）；目录不存在为空。
func (c *Ctx) namedKeys() []string {
	home, err := c.home()
	if err != nil {
		return nil
	}
	ms, _ := filepath.Glob(filepath.Join(home, keysDir, "*.json"))
	var names []string
	for _, m := range ms {
		if n := strings.TrimSuffix(filepath.Base(m), ".json"); keyName.MatchString(n) {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	return names
}

func keyLabel(ks KeySource) string {
	if ks.Name == "" {
		return "(default login)"
	}
	return ks.Name + " (from " + ks.Source + ")"
}

// saveKey 原子写入一个钥匙文件，权限 0600；name 为空是默认登录。
func (c *Ctx) saveKey(name string, cr Credentials) (string, error) {
	p, err := c.keyFile(name)
	if err != nil {
		return "", err
	}
	return p, WriteKeyFile(p, cr)
}

// WriteKeyFile atomically writes cr to path with mode 0600, creating the directory (0700). Tests use it through
// clienttest; `apa login` is the user-facing way.
func WriteKeyFile(path string, cr Credentials) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, _ := json.Marshal(cr)
	tmp, err := os.CreateTemp(filepath.Dir(path), ".key-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil { // CreateTemp 已是 0600
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// KeyPath is where a key named name lives under home ("" = the default login). It does not validate the name.
func KeyPath(home, name string) string {
	if name == "" {
		return filepath.Join(home, credentialsFile)
	}
	return filepath.Join(home, keysDir, name+".json")
}
