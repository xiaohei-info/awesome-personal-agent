// Package livehermes is what the live Hermes acceptance suites share about the APA plugin's setup (§17.4, Appendix A.5):
// the plugins take the apa executable and the Agent name from Hermes' config.yaml and the key from
// <APA_HOME>/keys/hermes.json; the static APA_AGENT=hermes covers the model's own terminal calls. Nothing else about APA
// travels through the environment. Test-only.
package livehermes

import (
	"strconv"

	"github.com/xiaohei-info/awesome-personal-agent/tests/isolation"
)

// Agent is the key name the plugins use (`apa --as hermes`).
const Agent = "hermes"

// Plugin is the APA plugin's name in Hermes (plugins/hermes is one plugin).
const Plugin = "apa"

// Enabled is the "plugins:\n  enabled:" block that enables the plugin.
const Enabled = "\nplugins:\n  enabled:\n    - " + Plugin + "\n"

// Settings is the plugins.entries block of config.yaml for the APA plugin; append it right after Enabled.
func Settings(apaBin string) string {
	return "  entries:\n    " + Plugin + ":\n      settings:\n        agent: " + Agent + "\n        apa_bin: " + strconv.Quote(apaBin) + "\n"
}

// WakeSettings is Settings plus what lets the plugin wake the session sessionKey: allow_gateway_injection and settings.session_key.
func WakeSettings(apaBin, sessionKey string) string {
	return "  entries:\n    " + Plugin + ":\n      allow_gateway_injection: true\n      settings:\n        agent: " + Agent + "\n        apa_bin: " +
		strconv.Quote(apaBin) + "\n        session_key: " + strconv.Quote(sessionKey) + "\n"
}

// Env saves url + token as the hermes key under apaHome and returns base plus APA_HOME and APA_AGENT for a Hermes process.
func Env(apaHome, url, token string, base ...string) ([]string, error) {
	if err := isolation.Agent(apaHome, Agent, url, token); err != nil {
		return nil, err
	}
	return append(base, "APA_HOME="+apaHome, "APA_AGENT="+Agent), nil
}
