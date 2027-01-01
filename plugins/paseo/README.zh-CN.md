# APA 的 Paseo 包装脚本

两个脚本，让 APA 把执行者作为 Paseo agent 运行（本机或远程 Paseo 守护进程），并在 APA 重启后接上还在跑或已跑完的运行。它们是外部 Agent 管理器声明（附录 A §A.2）的参考实现：`harness: paseo`，由 `launch` 启动，之后按标签 `apa_run=<run_id>` 找回。没有会话插件，只有执行者这一侧。英文版：[README.md](README.md)。

| 文件 | 作用 |
|---|---|
| `paseo-apa` | 声明用的 `launch` / `await` / `cancel` / `prepare`。需要 Python 3.9+（只用标准库）和 `paseo` CLI（按 0.17–0.21 写成）。 |
| `paseo-apa-usage` | 由 `launch`、`await`、`cancel` 调用，按 agent 在磁盘上留下的记录写 `<run_dir>/usage.json`。可选：没有它，运行只是不报用量。 |
| `declaration.example.json` | 声明模板，提供方与机器是占位符；`go test ./plugins/paseo` 用内核解析器检查它。 |
| `install.sh` | 把两个脚本链到 `~/.local/bin`（`PASEO_APA_BIN_DIR` 可改）。 |

## 安装

```sh
sh plugins/paseo/install.sh            # 打印设好的链接（声明里用它们的绝对路径）
```

`deploy/launchd/update.sh` 每次发版用 `install.sh --if-linked` 切换已有的链接，没有链接的机器不动。也可以直接拷贝两个文件，放在同一目录（`paseo-apa` 在自己旁边找 `paseo-apa-usage`）。

APA 以最小环境（`PATH`、`HOME` 等）启动脚本。若该 `PATH` 里没有 `paseo`（launchd、systemd 服务常缺 `~/.local/bin`），在下面的设置文件里写它的路径。

## 配置

**设置文件** `~/.config/paseo-apa/config.json`（键都可选；手动运行时 `PASEO_APA_CONFIG` 可指向别的文件；APA 服务的环境变量到不了脚本，所以设置只放这里；文件不是合法 JSON 时调用以 1 退出并给出解析错误）：

```json
{
  "paseo": "/usr/local/bin/paseo",
  "remote_cwd": {"machine-a:6767": "/srv/work"},
  "usage_remotes": ["machine-a"],
  "hermes_home": "~/.hermes"
}
```

| 键 | 含义 | 默认 |
|---|---|---|
| `paseo` | Paseo 可执行文件；把未知参数原样透传的包装器也可以（例如按 profile 列表展开 `--profile` 的包装器；此时在 `executor_args` 里声明 `profile` 而不是 `provider`）。 | `PATH` 上的 `paseo` |
| `remote_cwd` | 按 `--host` 取值给出的工作目录，用于没有项目仓库的远程运行（见下）。每个跑这类活的远程主机都要配。 | 无：通过 `ssh <host> pwd` 安全回退到远端家目录（探测失败时明确报错，不把本机目录发给远端） |
| `usage_remotes` | 本机查不到该运行的记录时，去问用量的远程机器 ssh 别名。 | 无 |
| `hermes_home` | Hermes 存放 `profiles/<name>/state.db` 的目录，用于统计 Hermes 后端的 agent；在跑 agent 的那台机器上读。 | `~/.hermes` |

**声明。** 复制 `declaration.example.json`，替换占位符，并把其中三处 `/home/user/.local/bin/paseo-apa` 改成 `install.sh` 打印的绝对路径（APA 不经 shell 拉起程序，`~` 不会展开）。用 `apa declare <文件>` 提交（或放进本机的 `declarations/` 目录），在 Web 上确认后生效（主文档 §14.12）。

**执行者怎么指向脚本。** 声明的 `headless.command`、`await`、`cancel` 写的是 `paseo-apa`；`executors` 里每一项是一个能跑活的位置：`handle.provider`（或 `handle.profile`）经 `executor_args` 变成 `--provider`（`--profile`），`handle.host` 变成远程守护进程的 `--host <host:port>`，`kind: remote-agent` 标远程项。`overrides.*.choices` 里列的模型和思考档会出现在执行者页。

模板里的 `steer` 与 `inspect` 经 `/bin/sh` 直接调用 `paseo`：APA 的 `PATH` 里没有 `paseo` 时，这里也写绝对路径。

## 脚本做什么

- **`launch <run_dir> <run_id> run …`** 启动 `paseo run`（声明里的 `--label apa_run=<run_id>` 是其他命令找回 agent 的依据），再写 `usage.json`。针对远端主机（`--host`），若 `<run_dir>` 中包含只读随行文件（`guideline.md`、`report-schema.json`、`materials/**`），会经单次 ssh 流式同步到远端 `~/.apa/runs/<run_id>/`（自动清理超过 7 天的旧目录）并改写提示词中的路径，使远端执行者无需 APA 密钥即可直接读大文档全文；`--output-schema` 保持本机路径，因为 `paseo run` 在本机读取该 schema。`--apa-prompt-file=<path>`（如 `{run_dir}/prompt.md`）从文件读提示词，代替 `{prompt}`；示例声明先给 `--apa-prompt-file={prompt_file}` 再给 `{prompt}`：流程回合有提示词文件，APA 不再放 `{prompt}`；不是流程回合的运行该参数为空，提示词照旧内联；超过 64 KiB 的提示词（Linux 单个参数上限 128 KiB）写入 `<run_dir>/prompt.md`（`--host` 时写到远端 `~/.apa/runs/<run_id>/prompt.md`），paseo 只收到一段让 agent 去读该文件的短提示词。agent 以 error 结束而 `paseo run` 仍退出 0 时不算成功，agent 的错误打印到 stderr。`paseo run` 中途断了而 agent 还在跑（追加请求打断了流、守护进程抖动）时，先查 agent，转成 `await` 继续，不报失败。
- **`await <run_id> [--host H]`** 按标签找到 agent 并等待。**结果从守护进程读**：agent 结束后，`await` 打印 `{"agentId": …}` 和 agent 最后一次回复（`paseo logs --filter text` 里最后一条 `assistant_message`），回复里含报告对象时打印报告对象。最后一条消息是用户的输入、即 agent 没回复就停了时，`await` 以 1 退出；agent 以 error 结束且没有报告时同样以 1 退出，并把它的错误打印到 stderr：先取最后一回合失败时的错误（`paseo wait --json`），没有再取时间线里最后一条 `error`（`paseo logs --filter errors`）；时间线读不出来时也照样报出。它不读任何本地报告文件，所以 APA 停机期间跑完的运行、APA 重启后丢了跟踪的运行，与仍在跑的运行一样被接上并取回结果。仍在运行的 agent 继续等，等待被打断就重连；追加请求、agent 等待授权都不会让等待提前结束。同一标签下有多个 agent（重复拉起）时，取在跑的，否则取未关闭的，同档取最新的。
- **`cancel <run_id> [--host H]`** 停掉带该标签的全部 agent；其中一个停失败时其余照停，失败体现在退出码上。
- **`prepare [--host H] --apa-repo URL --apa-item ID`** 准备并打印一次启动会用的工作目录；用来预热一台机器或检查它。

**启动的工作目录**，取第一个命中的：显式 `--cwd`；项目为该机器登记的检出（`--apa-checkout`）；按事项建的 git worktree `~/.apa/workspaces/worktrees/<owner>/<repo>/<item>`，分支 `apa/<item>`，从远端默认分支切出（APA 经 `--apa-base` 传来流程的基线分支或集成分支时改从它切出：远端没有这条分支就让启动失败，不改用默认分支；只有本回合的集成分支（见运行目录的 `turn-input.json`）在首个单元建出它之前可以不存在，这时从流程的基线分支切出，没有基线分支则从默认分支；远端已有 `apa/<item>` 本身时，新建的 worktree 接着它继续，别的机器推上去的工作不丢），缓存克隆在 `~/.apa/workspaces/repos/<owner>/<repo>`（`--apa-repo` 与 `--apa-item`；只跑 git，远程守护进程以主机名为别名经 ssh；重新启动沿用已有 worktree：没有未提交改动和未推送提交时重置到 `origin/apa/<item>`，别处变基过的分支也能跟上；有本地工作时只快进，快进不了就让启动失败；同一仓库的 git 操作在每台机器上按 `~/.apa/workspaces/locks/` 下的锁串行，本机用 `flock`，ssh 远端用 `flock` 或 `mkdir` 锁；该仓库其他干净、已全部推送且 7 天未用的 worktree 会被移除，分支保留；空仓库会明确报错）；否则取该主机的 `remote_cwd`。`--apa-*` 参数来自声明的 `remote_args`，不会传给 paseo。git 或 ssh 可能当作选项的克隆地址与事项 id 会被拒绝。

**退出码**（声明的 `exit_codes`；其余原样来自 paseo，视为真失败）：`75` 守护进程连不上、超时或无输出，APA 退避重试，不因此判失败或取消运行；`4` agent 还在列表里但进程已没有，读不到时间线；`3` 没有 agent 带该标签，启动没到达守护进程，APA 重新启动；`2` paseo 因重试也解决不了的原因拒绝启动（无效参数、未知 provider 或模型、认证、错误的 `--cwd`），不会被当成守护进程不可达或额度限制；`1` 且 stderr 带上游报错时是限流或额度（声明的 `exit_output.capacity`），否则是真失败。

## 检查

`python3 paseo-apa --selftest` 与 `python3 paseo-apa-usage --selftest` 不需要守护进程（假的 paseo 应答、假 git、假 agent 记录）；`go test ./plugins/paseo` 跑这两个并解析模板声明。对着运行中的守护进程，`paseo-apa await run_unknown` 退出 3。

## 移除

`rm ~/.local/bin/paseo-apa ~/.local/bin/paseo-apa-usage`，并在 Web 上移除声明。已启动的运行继续在 Paseo 下运行。
