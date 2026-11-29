package domain

import "sync/atomic"

// 部署语言（config.yaml 的 language，§16.2）：内核写给人与给 Agent 的文字（通知、简报、注入、内置提示词、
// 落进账本的说明句）按它取。apa serve 启动时设一次；Web 界面语言另由浏览器选（界面设计 §10），不随它变。
const (
	LangEn = "en"
	LangZh = "zh"
)

// english 为假时取中文原文：没调用 SetLang 的进程（单元测试、没有配置的 CLI）保持原有中文文字。
var english atomic.Bool

// SetLang 设部署语言；"en" 以外一律按中文。
func SetLang(lang string) { english.Store(lang == LangEn) }

// Lang 返回当前部署语言。
func Lang() string {
	if english.Load() {
		return LangEn
	}
	return LangZh
}

// T 按部署语言取一句文字的中文或英文。
func T(zh, en string) string {
	if english.Load() {
		return en
	}
	return zh
}

// Pair 是中英一对文字，供包级的表使用（表在启动前就初始化，取值时再按语言选）。
type Pair [2]string

func (p Pair) String() string { return T(p[0], p[1]) }
