// Package livehermes is what the live Hermes acceptance suites share about the APA plugins' setup (§17.4, Appendix A.5):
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

// Settings is the plugins.entries block of config.yaml for the APA plugins; append it right after "plugins:\n  enabled: ...".
// extra adds settings of other plugins in the same YAML shape (e.g. apa-wake's session_key).
func Settings(apaBin string, extra ...string) string {
	s := "  entries:\n    apa-core:\n      settings:\n        agent: " + Agent + "\n        apa_bin: " + strconv.Quote(apaBin) + "\n"
	for _, e := range extra {
		s += e
	}
	return s
}

// WakeSettings is the apa-wake entry naming the session wake turns go to.
func WakeSettings(sessionKey string) string {
	return "    apa-wake:\n      settings:\n        session_key: " + strconv.Quote(sessionKey) + "\n"
}

// Env saves url + token as the hermes key under apaHome and returns base plus APA_HOME and APA_AGENT for a Hermes process.
func Env(apaHome, url, token string, base ...string) ([]string, error) {
	if err := isolation.Agent(apaHome, Agent, url, token); err != nil {
		return nil, err
	}
	return append(base, "APA_HOME="+apaHome, "APA_AGENT="+Agent), nil
}
