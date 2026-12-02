package client

import "context"

const whoamiUsage = "usage: apa [--as <name>] [--session <id>] whoami"

func init() { Register("whoami", whoamiUsage, whoami) }

// whoami 报出本次调用用的是哪个钥匙文件、哪个地址，以及内核认出的身份（GET /whoami：凭据、种类、所属 Agent、会话、
// 是否按后台口径）。本地部分在前：钥匙文件缺失时错误体里也写明是哪一个来源。
func whoami(c *Ctx, args []string) error {
	if len(args) != 0 {
		return usage("whoami takes no arguments", whoamiUsage)
	}
	ks, err := c.Key()
	if err != nil {
		return err
	}
	cr, err := c.Credentials()
	if err != nil {
		return err
	}
	out := map[string]any{}
	if err := c.Do(context.Background(), "GET", "/whoami", nil, &out); err != nil {
		return err
	}
	out["source"], out["name"], out["file"], out["url"] = ks.Source, ks.Name, ks.File, cr.URL
	return c.Print(out)
}
