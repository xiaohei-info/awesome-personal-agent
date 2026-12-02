# Hero Demo Storyboard (30–60s GIF / Short Video)

This storyboard defines a 45-second silent-friendly screen recording (usable as an animated WebP/GIF or MP4 in `README.md` and `README.zh-CN.md`) to replace the static hero screenshot (`docs/screenshots/web-today.png`) once recorded.

## Recording setup

- **Target length**: 45 seconds (acceptable range: 30–60s), 16:9 (`1440 × 900` or `1280 × 720` crop to the main panel, crisp at 1×/2×).
- **Data hygiene**: Use a throwaway local `APA_HOME` populated with the existing demo persona from `site/README.md` ("Claire": side project *Trail-map app*, kitchen renovation, household). Never record real emails, account names, keys, or local paths.
- **Deterministic timestamps**: Build with `go build -tags apa_testclock` so on-screen times match the Wednesday morning story (08:05).
- **Drop-in target**: Save rendered asset as `docs/screenshots/demo-workbench.gif` (or `.webp` / GitHub-hosted `.mp4`) and swap the hero `![...](docs/screenshots/web-today.png)` line in `README.md` and `README.zh-CN.md`.

## Shot list

| Time | Duration | Screen / Action | On-screen caption (EN / ZH) | What it proves |
| --- | --- | --- | --- | --- |
| `0:00–0:06` | 6s | Open **Today** (`http://127.0.0.1:7777`): highlight the 3 items in *For you to decide*, 3 *Proposals*, and today's schedule grouped by project. | *One workbench behind your Agents.* / *你的 Agent 背后，只需要一个工作台。* | Immediate clarity: not another chat window. |
| `0:06–0:16` | 10s | Click into **For you to decide**: show the kitchen quote question with numbered options (`1` / `2`) and the overnight Android 15 fix (PR #147) waiting for review. Press `2` to pick Vendor B; card resolves cleanly. | *One concrete question, one keystroke.* / *一次一个具体问题，按一下就定。* | Decisions do not stall across terminals; no timeout default. |
| `0:16–0:26` | 10s | Open the **Write release notes for 1.3** item thread. Type `@coder Draft 1.3 release notes from PR #147` and send. Show the delegated child item appearing with a live running badge. | *Delegate to any registered executor with `@`.* / *在事项里 `@` 执行者，APA 自动拉起并计时。* | Managed delegation across executors without switching windows. |
| `0:26–0:36` | 10s | Brief split/terminal overlay showing an Agent calling `apa context` and `apa why <id>` (structured JSON output showing provenance, matching rule, and who decided). | *Every Agent shares one ledger — replayable with `apa why`.* / *任意 Agent 共用一本账，全过程可用 `apa why` 回放。* | Cross-Agent context + auditability, not black-box chat logs. |
| `0:36–0:45` | 9s | Flash **Settings › Agents › Permission card** (showing the 10 groups, *Decide for me* off by default, user-only lock) → end card with `apa init && apa serve` and the 1-line Agent install prompt. | *Kernel-enforced permission cards. Self-hosted in 1 minute.* / *内核强制权限卡，1 分钟自托管跑起来。* | Trust boundary + immediate conversion CTA. |

## Post-production checklist

- [ ] Strip all metadata from the exported GIF/WebP/MP4 (`exiftool` or `ffmpeg -map_metadata -1`).
- [ ] Keep file size under ~3–4 MB for fast GitHub README loading (or upload `.mp4` via GitHub issue/PR attachment for native video playback).
- [ ] Verify no real hostnames, user names, tokens, or `~/...` paths appear in any frame.
- [ ] Update the hero image reference in `README.md` and `README.zh-CN.md`.
