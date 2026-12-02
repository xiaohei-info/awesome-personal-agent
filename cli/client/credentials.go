package client

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"regexp"

	"github.com/xiaohei-info/awesome-personal-agent/kernel/config"
	"github.com/xiaohei-info/awesome-personal-agent/kernel/domain"
)

const (
	credentialsFile = "credentials.json" // the default login
	keysDir         = "keys"             // named keys: keys/<name>.json
)

// Credentials 是 CLI 调内核所需的地址与 token。
type Credentials struct {
	URL   string `json:"url"`
	Token string `json:"token"`
}

// keyName is the shape of a key name (an Agent or declaration name such as hermes or reviewer@box).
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
	c.creds = &cr
	return cr, nil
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
