# 附录 D：适配对象与实测结论

> 主文档只写类别，不写厂商和产品的名字（命名约定见主文档开头）。本附录列出本版随发行附带的适配对象、它们各自的专属约定和实测结论。这里出现的每个名字都在 APA 的通用契约之后，可替换、不唯一：换掉任何一个，都不改内核、能力包规则和 HTTP API。harness 一侧的细节在[附录 A](appendix-a-harness.md)。

## D.1 本版适配的对象

| 主文档里的称呼 | 本版适配 | 位置 | 所在的通用契约 |
|---|---|---|---|
| 首批 harness（界面称 Agent） | Hermes | `plugins/hermes` | harness 插件接口（主文档 §11.2、附录 A） |
| 即时通讯渠道 ext | Telegram，用成熟的 Bot SDK | `ext/telegram` | 渠道 ext 协议（主文档 §10.3） |
| 推送渠道（内置连接插件） | Bark（官方服务或自建服务器） | `connectors/bark` | 渠道接口（主文档 §10.3）；字段映射与实测项见 D.5 |
| 笔记库打开方式的预设 | Obsidian：`obsidian://open?vault={vault}&file={path}`（默认选中） | `web/src/features/settings-vaults` | 笔记库的 `open_url` 模板（主文档 §12.8）。只是前端的一条预设字符串，内核不认识它；换应用只改这一项，或在高级里写自定义模板。参数值按 URI 组件编码是该应用帮助文档的要求，官方页未直接核实；在应用里真实打开由本机升级验证 L22 覆盖 |
| 代码托管平台来源 | GitHub（`source_type: github`） | `sources/` | Source 执行契约（主文档 §9.2） |
| 邮件 CLI | himalaya | `sources/` | Source 执行契约，自定义脚本（主文档 §9.7） |
| 日历 CLI | gog calendar（Google 日历） | `sources/` | 同上 |
| 桌面系统自带的邮件、日历、提醒事项应用 | apple-pim 的三个 CLI（macOS） | `sources/applepim` | 同上 |
| webhook 校验方案 | GitHub 类、GitLab 类、Slack 类，以及通用共享 token | `packs/inbound-triage` | 能力包的声明式校验方案（主文档 §9.5、附录 C.5） |

RSS/Atom、通用 HTTP JSON 轮询、本地目录监视三个拉取程序不对应具体产品，不在本表。

**来源的接入声明与显示名**（主文档 §9.1）：每个来源接入都必须有名字。仓库自带的每个来源程序在自己的目录里带一份 `source.yaml`，写明它登记出的来源叫什么；登记（Web、`apa source add`、`sources.json`）不带名字时取声明的名字，带了以带的为准，都没有就拒绝登记。声明随 `apa` 主程序嵌入（`sources/declarations.go`），发布物不另带文件；名字只用于显示，不经 stdin 交给来源程序，适配器不需要处理它。

| 来源程序 | 声明的名字（中文 / 英文） | 同一程序多个实例怎么区分 |
|---|---|---|
| `apple-pim-source` | 按 `config.kind`：`mail` 为"`{account}` 邮件 / `{account}` Mail"（如"iCloud 邮件""QQ 邮件"），`calendar` 为"Apple 日历 / Apple Calendar"，`reminders` 为"提醒事项 / Reminders"；邮件没有 `account` 时为"Apple 邮件" | 邮件按账户名；同类日历或提醒事项接多个时登记时起名 |
| `mail-himalaya` | "`{account}` 邮件 / `{account}` Mail"（`account` 是邮件工具里的账户名，如 `gmail` 得到"gmail 邮件"）；没有 `account` 时为"邮件 / Mail" | 按账户名 |
| `calendar` | "Google 日历 / Google Calendar" | 登记时起名 |
| `github-source` | "GitHub"；`source_type` 为 `github` 的 webhook 来源同名 | 登记时起名 |
| `rss-source` | "RSS 订阅 / RSS feed" | 登记时起名 |
| `http-json` | "JSON 接口 / JSON endpoint" | 登记时起名 |
| `dir-watch` | "文件夹 / Folder" | 登记时起名 |

**发件人是否可信**（主文档 §9.1）：同一份 `source.yaml` 里的 `sender` 段。界面对本人只显示"可信"或"需确认"一个结论，本人不能改。

| 来源程序 | 结论 | 按事件类型细分 | 依据 |
|---|---|---|---|
| `github-source`；`source_type` 为 `github` 的 webhook | 可信，格式提示"GitHub 用户名"，能推出本人身份（`identity` 模式取 `GET /user` 的 `login`） | `*.opened`、`*.commented`、`pr.review_commented`、`pr.reviewed` 可信；`*.updated`、`*.closed`、`*.merged`、`notification.*` 不带发件人 | 作者取自接口返回的 `user.login`（webhook 取验签后的 `sender.login`），由平台填写。聚合出的更新与关闭事件不知道动作者，通知接口不给动作者 |
| `mail-himalaya` | 需确认 | — | 取不到可信的认证结果信头（D.3 `MEAS-MAIL-AR`） |
| `apple-pim-source` | 需确认 | 提醒事项不带发件人 | 邮件的认证结果信头能否取到待实测（主文档 §21.3 `MEAS-MAIL-DMARC`）；日历组织者由对方写入 |
| `calendar` | 需确认 | — | 组织者由对方的邀请写入 |
| `rss-source`、`http-json` | 需确认 | — | 作者与字段由对方写 |
| `dir-watch` | 需确认 | 全部不带发件人 | 没有发件人 |

写法：

```yaml
sender:
  trust: verified            # 或 unverified
  types: {"issue.updated": none, "notification.*": none}   # 可选；值 verified、unverified、none
  hint: {zh: GitHub 用户名, en: GitHub username}         # trust 为 verified 时必填
  self: identity             # 可选：程序支持 identity 模式（主文档 §9.2）
```

"登记时起名"的程序再登记第二个实例而不带名字时，声明出的名字已被占用，返回 409，提示起名；不会自动加序号。`hosted-reader` 是托管文档读取器，不登记为来源，没有声明；它随主程序发行，内核依次找主程序同目录、发布包里的 `../sources/`，都没有时按名字从 `PATH` 找。

**来源程序作者**：新增或换掉一个来源程序，在它的目录里写 `source.yaml`，声明显示名是接入的必填项。字段：`program`（`command` 第一个词的文件名部分）、`default`（中英各一份的名字，不含占位，必填）、`name`（可选的名字模板，`{字段}` 取 `config` 里同名的字符串值，取不到值时用 `default`）、`by` 与 `names`（可选：按 `config` 的 `by` 字段取值选模板，优先于 `name`）、`webhook_source_type`（可选：同一 `source_type` 的 webhook 来源也按本声明取名）。例：

```yaml
program: apple-pim-source
by: kind
names:
  mail: {zh: "{account} 邮件", en: "{account} Mail"}
  calendar: {zh: Apple 日历, en: Apple Calendar}
  reminders: {zh: 提醒事项, en: Reminders}
default: {zh: Apple 邮件, en: Apple Mail}
```

`sources/declarations_test.go` 要求 `sources/*/cmd/*` 下每个来源程序都有声明，且声明带 `sender` 段。仓库之外的来源程序没有声明位置，登记时必须带名字（`sources.json` 的 `name`、`apa source add --name` 或 Web 的名字一栏）。账本只存一种语言的名字，取中文；Web 新登记表单按界面语言预填，本人可改。

**升级补名**：升级前登记的来源没有名字，`apa serve` 启动时先按上面的声明补；取不到声明的（自定义脚本等）为了兼容按 `source_type` 起名（`cli/serve/assemble.go:sourceKindNames`：`mail` 邮件、`calendar` 日历、`reminder` 提醒事项、`github` GitHub；表里没有的按来源类型称"定时拉取""自定义脚本""外部推送"），同名加序号，并在健康视图留一条"建议起名"的说明。

## D.2 邮件与日历的工具适配

共同约定见主文档 §9.7，这里是各工具的取数方式与专属约定。

| 类别 | 范围 | 工具 | 取数方式 | 鉴权（归工具） |
|---|---|---|---|---|
| 邮件 | 本版 | himalaya（IMAP、JMAP、Gmail 等） | `himalaya envelope search`、`message read`，加 `--json` | 口令由工具配置里的口令命令取得；OAuth 由外部的令牌工具提供，工具的 2.x 版本不含 OAuth 流程 |
| 日历（Google） | 本版 | gog calendar | `gog --no-input --json --enable-commands=calendar --account=<账号> calendar events` | `gog auth`，自行刷新令牌；无桌面环境用它的加密文件后端，口令经 `credentials_path` 交给适配器 |
| 邮件、日历、提醒事项（macOS 自带应用） | 本版（适配器 `apple-pim-source`） | apple-pim 的 `mail-cli`、`calendar-cli`、`reminder-cli` | `mail-cli messages`、`mail-cli get`、`calendar-cli events`、`reminder-cli items`，加 `--format=json` | 系统授权（邮件的自动化与索引读取、日历、提醒事项），不需要邮箱口令；授权归"启动工具的应用"，后台服务拉起时经辅助应用 |
| 邮件（Google） | 后续 | gog | `gog --no-input --json --enable-commands=gmail --account=<账号> gmail search` | 同 gog calendar |
| 日历（CalDAV 等） | 后续 | vdirsyncer + khal | `vdirsyncer sync` 同步到本地，再 `khal list --json <字段>` | vdirsyncer 配置（口令命令或 OAuth） |

本版日历 CLI 只覆盖 Google 日历；其他日历服务等后续适配器，或由用户按主文档 §9.2 自写脚本接入。

**各工具的专属约定**：

| 约定 | 内容 |
|---|---|
| gog 凭据文件 | `credentials_path` 指向的 `KEY=VALUE` 文件与 gog 的 `keyring.env` 写法兼容。适配器只取 `GOG_KEYRING_PASSWORD`（必填）和 `GOG_KEYRING_BACKEND`（缺省 `file`），其余键忽略。文件可以是指向 gog 自己 `keyring.env` 的符号链接。未登记 `credentials_path` 时不注入，适合 gog 用系统钥匙串的桌面环境 |
| gog 账号 | 登记在来源 `config.account`（gog 已登录的邮箱，见 `gog auth list`），适配器以 `--account` 传入 |
| gog 只读 | gog v0.9 没有只读开关，`--enable-commands` 只能限制到顶层命令（如 `calendar`，其下的 `create`、`delete` 仍可用）。日历适配器带 `--enable-commands=calendar` 挡住其他服务，只读由适配器只调用 `calendar events` 保证 |
| Google 的时间精度 | 创建时间只到秒，更新时间带毫秒，所以"更新时间按秒晚于创建时间"才算 `event.updated` |
| himalaya 版本 | JSON 标志在不同版本分别是 `--output json` 和 `--json`；适配器运行时比对 `--version` |
| Apple 应用 | 一个适配器 `apple-pim-source`，`config.kind` 选 `mail`、`calendar`、`reminders`，各登记一个来源（`source_type` 分别为 `mail`、`calendar`、`reminder`；建议带上 `name`，如"Apple 日历"，以便与 Google 日历的来源区分）。`mail` 的 `account` 是邮件应用里的账户名，每个账户一个来源；`calendar` 的 `calendars`（名或 ID，缺省全部）用来只收不与其他日历来源重复的日历；`reminders` 的 `lists` 缺省全部，取未完成且有到期日的 `upcoming` 与 `overdue`。事件类型：邮件 `mail.received`（id 为 Message-ID）；日历 `event.created` / `event.cancelled`（工具不给更新时间，id 为工具日程 id、实例日期与内容摘要，关联键去掉摘要）；提醒事项 `reminder.due`（id 为提醒 id 加内容摘要，关联键为提醒 id），以及离开未完成集合的 `reminder.completed`、`reminder.out_of_view`（见下文"离开未完成集合的提醒"）。邮件用 `--engine=sqlite` 只读索引与邮件文件，不经应用，不改已读标记；邮件按 `--since` 最旧优先取，游标推进到已读部分。三个工具没有版本参数，输出契约靠必填字段校验（缺字段、`success` 为 false 返回 2），录制样本在 `sources/applepim/testdata`。`config.bin_dir` 指定工具目录（缺省按 `PATH`） |
| Apple 应用的系统授权 | 日历和提醒事项的系统授权归启动工具的应用，后台服务拉起时没有可授权的应用。`config.helper_app` 指定辅助应用，填上后适配器经 `open -W -n -a`（`-n`：多个来源并发时各开一个实例，否则运行中的辅助应用收不到参数）让辅助应用成为授权主体；因 `open` 不回传退出码，这条路径以 stdout 为空判失败，stderr 含授权拒绝字样返回 2。授权由本人在系统弹窗或系统设置里给，APA 不代办 |

邮件线程关联键（主文档 §9.7）在各邮件适配器里的取法：事件的 `correlation_keys` 含 `thread:<线程根 Message-ID>`，线程根取 `References` 的第一项，没有则取 `In-Reply-To`，都没有则是邮件自己的 Message-ID；取不到线程头时只给自己的，回信按普通事件处理。himalaya（`sources/mail`，1.x 范围）在读取正文的同一次调用里加 `-H Message-ID -H References -H In-Reply-To`（仍带 `--preview`），输出的头部块按名取值、支持折行；2.x 范围未实测线程头，只给自己的 Message-ID。apple-pim（`sources/applepim`，`config.kind=mail`）给 `mail-cli get` 加 `--include-source`（`--engine=sqlite` 下返回原始邮件），用标准库解析出信头后取两个线程头。两个适配器写出的键一律带尖括号，由 `sources/internal/content.MailKeys` 生成；通知邮件在线程键之后另给 `owner/repo#N`（取自下面的对象链接）。录制样本：`sources/mail/testdata/1.1.0/thread/`（原信、带 References 与 In-Reply-To 的回信、只带 In-Reply-To 的回信、多级回复），`sources/applepim/testdata/messages-thread.json` 与 `get-mid-p*.json`。

**通知邮件的对象链接**：代码托管平台（GitHub）发的通知邮件，两个邮件适配器都在事件的 `link` 里填它所说对象的规范链接 `https://github.com/<owner>/<repo>/pull/<编号>`（issue 为 `/issues/<编号>`），与 github 来源同一对象的事件链接逐字相同，内核按合并键"同一链接"在生成建议时就把邮件与平台事件并成一条（主文档 §9.3）。只在发件地址是 `@github.com` 且自己的 Message-ID、`References` 或 `In-Reply-To` 里有平台的写法 `<owner/repo/pull|issues/编号[/…]@github.com>` 时才填；其他邮件不填 `link`。取法在 `sources/internal/content.NotificationLink`，两个适配器共用；平台改了 Message-ID 写法时只改这一处。已入账的旧事件不自动回填；本人可运行一次性回填程序 `sources/internal/mailbackfill`（附录 B.6），它按同一取法补线程头可认的，另按 `content.NotificationBodyLink` 认正文的「view it on GitHub」页脚（全文只说一个 PR 或 issue 时才认），取不到的不写。录制样本：`sources/mail/testdata/1.1.0/notify/`。

**统一时间字段**（主文档 §9.2）：两个日历适配器都填 `starts_at`、`ends_at`，全天日程另填 `all_day: true` 并把起止写成当地日期（Google 日历按 `start.date` 还是 `dateTime` 区分，Apple 日历按 `isAllDay` 区分）；`apple-pim-source` 的提醒事项把到期日填进 `due_at`（只到日的保留日期精度，带时刻的转 RFC3339）。`occurred_at` 含义不变（仍是事件自身的发生时间或工具给的到期/开始时间），到期与起止以统一字段为准。两者都保留原来的 `headers`（`Due`、`Start`、`End`）供人阅读，内核不再读它。

**没有到期日的提醒事项**（主文档 §21.1 决定 75）：`apple-pim-source` 的 `reminders` 另有配置 `undated_lists`（列表名或 ID 的数组，缺省为空）。列在其中的列表，未完成的提醒不论有没有到期日都产出事件：有到期日的仍是 `reminder.due`，没有到期日的是 `reminder.open`，`occurred_at` 取提醒的创建时间（工具不给时取本次拉取的时刻），`summary` 写列表名。两种类型的事件 id 与关联键构成相同（关联键是提醒 id），所以提醒改了标题仍是同一个关联键，后来补上到期日时按来源对象更新写回原事项。没有列在 `undated_lists` 里的列表行为不变。来源只读：事项完成后不回写、不删除那条提醒。工具取"未完成、不论到期日"的参数待实测（`MEAS-REM-UNDATED`），没有专门的筛选时取该列表的全部未完成提醒，由适配器筛。内置规则 `reminder-open` 把它直接列为建议（附录 C.14）。

**离开未完成集合的提醒**：提醒事项工具的"已完成"筛选返回全部历史，按它取会触发条数上限，所以适配器按差集找出变化、再逐条核实。游标记着拉取范围的指纹（`lists` 与 `undated_lists`）和上一轮看到的未完成提醒（id 到标题）；这一轮不在未完成集合里的，各用只读的按 id 读取（`get`）核实一次：读到已完成的发 `reminder.completed`（`occurred_at` 取完成时间）；仍未完成的（到期日移出了 `upcoming`、去掉了到期日、换了列表）与找不到或这一条不允许读的，发 `reminder.out_of_view`，`summary` 写明原因并注明不表示完成。两种事件的关联键都是提醒 id，标题沿用上一轮。类型本身就区分"已完成"与"只是看不到了"，所以来源的外发范围只给元数据时，简报也不会把后者读成已完成。每轮至多核实 20 条，其余留在游标里下一轮再核；核实时其他读失败（超时、工具报错）整轮失败，游标不前进，下一轮重试。工具的读取契约见 D.3 `MEAS-REM-GET`。首次拉取、升级前的时间串游标、拉取范围变了时，这一轮只建立基线，不发。内置规则 `reminder-status` 把两种事件作为挂靠消息记在这条提醒建出的事项上，不改标题与正文，也不关闭事项；没有事项的只记 `ignored`。工具区分不了删除与移到不允许读的列表，两者都记为读不到。


## D.3 工具的实测结论

版本：himalaya v1.1.0（对测试 IMAP 邮箱）、gog v0.9.0（真实 Google 日历，只动带固定测试前缀的临时事件，测后删除）。每行先写被测命题。

| 项 | 结论 | 说明与实测版本 |
|---|---|---|
| `MEAS-MAIL-SEEN` | 有条件成立 | 命题：读正文不改已读标记。`message read --preview` 前后标记不变；不加 `--preview` 的 `message read` 在该测试邮箱上标记也没变，但其他 IMAP 服务器可能在非预览读取时置已读，所以适配器一律带 `--preview`。himalaya v1.1.0，仅一个邮箱服务实测 |
| `MEAS-MAIL-MSGID` | 不成立 | 命题：`envelope list` 的 JSON 带 Message-ID。字段只有 `id`（IMAP 序号）、`flags`、`subject`、`from`、`to`、`date`、`has_attachment`，没有 Message-ID；用 `message read --preview -H Message-ID <id>` 取，输出 `Message-ID: <…>` 后接空行和正文，与读正文是同一次调用。himalaya v1.1.0；2.x 未实测 |
| `MEAS-MAIL-AR` | 不成立 | 命题：能在不改已读标记的前提下取到收件服务加的认证结果信头。`message read --preview -H Authentication-Results` 遇到多条同名信头只输出**最后一条**，即最靠近发件人、可被发件人伪造的那条，收件服务加在最上面的那条取不到；`message export --full` 能取到全部原始信头，但会把信置为已读。所以邮件来源声明为需确认。himalaya v1.1.0，在合成的本地邮箱上实测（一条收件方结果在上、一条伪造结果在下），未对真实邮箱运行；IMAP 后端未测 |
| `MEAS-MAIL-AUTH` | 成立 | 命题：认证失败可识别。错误口令与服务不可达都以退出码 1 失败，没有专用退出码，区别只在 stderr：前者含 `Invalid credentials`，后者含 `Connection refused`。适配器按 stderr 文本识别并返回 2。himalaya v1.1.0 |
| `MEAS-CAL-INCR` | 不成立 | 命题：gog 有增量查询。`calendar events` 只有 `--from/--to`、`--days`、`--query`、`--max`、`--page` 一类窗口与分页参数，没有按更新时间或同步令牌取增量的选项；返回的 `nextPageToken` 只用于分页。做法是每次取前瞻窗口，内核按事件 id 去重。gog v0.9.0 |
| `MEAS-CAL-IDS` | 成立 | 命题：JSON 带 UID、RECURRENCE-ID 和更新时间。每个日程带 `iCalUID`、`updated`、`created`、`etag`；重复事件的实例另带 `recurringEventId` 和 `originalStartTime`，后者即 RECURRENCE-ID。gog v0.9.0 |
| `MEAS-CAL-RECUR` | 成立 | 命题：重复事件按窗口展开为实例。`FREQ=DAILY;COUNT=3` 的日程在窗口内列出 3 个实例，id 为主日程 id 加 `_<开始时间>`，`iCalUID` 相同，`originalStartTime` 各异；删除后窗口内不再出现。创建命令无法关闭日历默认提醒。gog v0.9.0 |
| `MEAS-CAL-AUTH` | 成立 | 命题：认证失败可识别。账号没有令牌：退出码 1，stderr `No auth for calendar <账号>`；keyring 口令不对：退出码 1，stderr 含 `integrity check failed`。没有专用退出码，适配器按 stderr 识别并返回 2。gog v0.9.0 |
| `MEAS-CAL-FLAGS` | 成立 | 命题：gog 没有只读开关。传入 `--readonly` 即以 `unknown flag` 失败；`--enable-commands` 只认顶层命令，写成 `calendar.events` 之类的子命令会连 `calendar` 一起禁用。API 命令要 `--account`（或 gog 自己的缺省账号），使用文件 keyring 时还要 `GOG_KEYRING_PASSWORD`。gog v0.9.0 |
| `MEAS-REM-GET` | 成立 | 命题：`reminder-cli get --format=json --id=<id>` 只读返回单条提醒，带完成状态与完成时间，找不到可识别。输出为 `{"success":true,"reminder":{…}}`，`reminder` 含 `id`、`title`、`isCompleted`、`list`、`listId`、`priority`，按需含 `dueDate`、`notes`、`alarms`，已完成的含 `completionDate`（UTC，形如 `2026-01-03T09:30:00Z`）；找不到时退出码 1、stdout 为空、stderr 为 `Error: Reminder not found: <id>`，适配器按 `reminder not found` 识别。apple-pim 的 reminder-cli（无版本参数），本机只读实测一条已完成的提醒与一个不存在的 id，未改任何提醒；去除个人内容的样本在 `sources/applepim/testdata` |

尚未证实的条目，以及由谁证实：

| 项 | 需实测的结论 | 由谁证实 |
|---|---|---|
| `MEAS-MAIL-THREAD` | himalaya 与 `mail-cli` 在读取正文的同一次调用里能否取到 `References`、`In-Reply-To` 头 | **录制样本部分（W1 开发验收）已有结论**：两个适配器的契约测试都断言回信的 `correlation_keys` 含原信的 `thread:<Message-ID>`。`mail-cli`：成立。`get --engine=sqlite --include-source` 返回 `message.source`（原始邮件，含全部信头），不带它时没有任何线程头字段；`message.attachments` 只有序号与名字。himalaya 1.1.0 见 D.2 的录制样本 |
| `MEAS-MAIL-DMARC` | `mail-cli get --include-source` 在 `--engine=sqlite` 下能否返回原始信头、是否改已读标记、字段名；收件服务的标识按账户配置还是按服务推定；`mail-cli accounts` 是否带邮箱地址。`mail-cli auth-check` 只做 DKIM 与 SPF、自带一份发件人名单，不用它 | 把 apple-pim 邮件声明为可信之前的验收（主文档 §21.3） |
| `MEAS-RAW-MAIL` | himalaya 与 `mail-cli` 能否在不改已读标记的前提下给出完整正文、HTML 原文、全部信头与附件清单（D.8） | 录制样本部分由 W17 的契约测试证实；真实工具由本机升级验证 L15、L16（主文档 §20.4） |
| `MEAS-RAW-ATTACH` | 两个邮件工具能否按句柄取回单个附件且不改已读标记 | 本机升级验证 L16 |
| `MEAS-REM-UNDATED` | `reminder-cli items` 有没有"未完成、不论到期日"的筛选值 | 录制样本部分由 W23 的契约测试证实；真实工具由本机升级验证 L23 |
| `MEAS-ADAPT-GMAIL` | gog 邮件结果的粒度（线程或消息）及其增量查询方式 | 接入该适配器时的验收 |
| `MEAS-ADAPT-KHAL` | `khal list --json` 没有更新时间字段时如何识别更新；重复事件的展开 | 接入该适配器时的验收 |

**来源原文的实测结论**写回 D.8 的表。

## D.4 代码托管来源与 webhook 校验方案

- **拉取程序**：本版附带 GitHub 的拉取程序，产出 Issue、PR、评论、通知四类事件，并在每次拉取时比对仓库默认分支根目录 AGENTS.md 的 blob sha（主文档 §12.5）。来源类型登记为 `github`，内置规则按它匹配（附录 C.14）。
- **评论**：按仓库另取 `GET /repos/{owner}/{repo}/issues/comments?since=` 与 `GET /repos/{owner}/{repo}/pulls/comments?since=`，每条评论一个事件（`issue.commented`、`pr.commented`、`pr.review_commented`；issues/comments 里 PR 上的普通评论按 `html_url` 认作 `pr.commented`），id 只含评论 id，编辑后再读到的由去重吸收；`sender` 为评论的 `user.login` 并已核实，关联键取所属 issue 或 PR 的 `owner/repo#编号`，因此挂到已有事项上成为挂靠消息。两类评论各有自己的游标流，与 issue 列表共用每次运行的条数上限。Issue 与 PR 的 `updated`、`closed`、`merged` 由列表的时间字段推出，不知道动作者，不带 `sender`。webhook 侧 `inbound-triage` 包另有三个映射：`github-issue-comments`（`issue_comment` 的 `created`，一律 `issue.commented`，因为载荷里 issue 与 PR 的评论同形）、`github-pr-reviews`（`pull_request_review` 的 `submitted`，`pr.reviewed`）、`github-pr-review-comments`（`pull_request_review_comment` 的 `created`，`pr.review_commented`）；编辑与删除不映射；`sender` 取 `$.sender.login`，验签通过才算已核实。
- **仓库简写**：托管型材料的只读读取器把 `owner/repo` 简写展开成 GitHub 地址；默认站点只在读取器里认定，内核只保存登记的写法（主文档 §12.3）。
- **校验方案**（`inbound-triage` 包的声明式数据，附录 C.5）：

| 方案 | 做法 | 适用 |
|---|---|---|
| `hmac-sha256-header` | 对请求体做 HMAC-SHA256，签名在 `X-Hub-Signature-256` 头，投递 id 取 `X-GitHub-Delivery` | GitHub 类 |
| 平台 token 头 | 比对固定请求头里的共享 token | GitLab 类 |
| `slack-style` | 对 `v0:{时间戳}:{请求体}` 做 HMAC-SHA256，并同步应答 URL 验证握手 | Slack 类 |
| 通用共享 token | 请求头或查询参数里的共享 token | 其他系统 |

## D.5 即时通讯渠道

本版的渠道 ext 是 Telegram：独立进程，长轮询领取投递，用成熟的 Bot SDK 收发。本人的 harness 也连着 Telegram 时，ext 用单独的 Bot，因为同一个 Bot 不能同时有多个长轮询消费者。渠道在 `/settings/policy` 的 `channels` 段登记为 `telegram`。

- **回答人**：ext 一律以 Telegram 分配的数字用户 ID（`from.id`）作为回答人，不用可改、可被他人重新注册的用户名。
- **识别 ID**：本人在"设置 › 渠道"点"识别我的 ID"，页面给出口令；本人在与 Bot 的私聊里发 `/start <口令>`（只发口令也行），ext 把 `from.id` 与 `@用户名` 经 `POST /channels/identify` 上报，回一句"已收到，回网页确认"，本人在网页点"加上"才写入名单。口令无效时 Bot 不回话；私聊之外的会话不处理识别。识别只在内核内存里，10 分钟有效，内核重启即作废。
- 旧版本写着用户名的回答人条目升级后不再匹配，按主文档 §16.5 识别一次。

其他渠道（企业协作工具、其他聊天应用、邮件发信）按同一份渠道 ext 协议实现，不改内核。

**规划中的内置渠道**（主文档 §20.3 W25.2、W25.3）：Telegram 从上述 ext 搬进 `connectors/telegram`；飞书（官方 `oapi-sdk-go/v3` 的长连接，仅企业自建应用）进 `connectors/feishu`。主文档 §21.3 的 `SPIKE-IM-WS`、`SPIKE-IM-SETUP`、`SPIKE-IM-DEDUPE`、`SPIKE-IM-SIZE` 指的就是飞书：长连接收事件与卡片回传交互并 3 秒内应答、最少开通步骤与权限名、发消息的 `uuid` 去重、SDK 带来的二进制增量。未实测；实测需要一个专供测试的企业自建应用，不用任何生产应用。

**内置渠道：Bark**（`connectors/bark`，主文档 §10.3）。推送到苹果设备，只用标准库调用 Bark 推送服务的 HTTP 接口：`POST <服务器>/push`（JSON），自检用 `GET <服务器>/ping`。服务端以 `bark-server`（MIT）为准，官方公共服务是默认地址，自建服务器开了登录验证时按 HTTP Basic Auth 带登录名与密码。

| 项 | 内容 |
|---|---|
| 能力 | 都为假，只能看：决策提醒只带需要登录的 Web 链接（~~带一次性表单链接，web_only 的决策只带 Web 链接~~ **已取消（2026-11-20）**） |
| 配置 | 服务器地址（默认官方服务）、等你决定的提醒是否用时效性通知（默认是）；高级里是通知分组（默认 `APA`，留空也归到 `APA`）、登录名 |
| 凭据 | 设备密钥；登录密码（自建服务器开了登录验证时） |
| 字段映射 | `title` ← 标题；`body` ← 摘要与推荐（Markdown 链接由内核去掉只留文字，截断到 600 字）；`group` ← 通知分组（空时为 `APA`）；`url` ← 表单链接，没有就用 Web 链接；`level` ← 决策且开了时效性通知时为 `timeSensitive`；`id` ← 幂等键（投递 id + 版本）。没有值的字段不发 |
| 问题代码 | 401、403 → `auth_failed`；429 → `rate_limited`；5xx 与连不上 → `unreachable`；其他非 2xx 或返回体 `code` 不是 200 → `rejected`（多是设备密钥不对） |
| 已知限制 | 只有苹果设备；服务端回 200 只表示已交给苹果的推送服务；标题与摘要经过推送服务器和苹果的推送通道，自建服务器也一样（首版不做端到端加密推送）；表单链接要求手机能打开 APA 的外部地址 |
| 未实测 | `SPIKE-PUSH-PARAMS`、`SPIKE-PUSH-FORM`（主文档 §21.3）。仓库里的契约测试只对本地替身服务，不连真实服务 |

## D.6 服务商一侧的鉴权摩擦

Gmail、Google 日历、Google Drive 这类服务要用户自备 OAuth 客户端，测试模式下的授权约七天过期。鉴权交给工具后这个摩擦依然存在：配置按工具文档走，例如把 OAuth 应用发布出测试模式；认证失败时来源返回退出码 2，记为认证或配置失败，健康视图提示重新登录，不建事项（主文档 §9.2）。能用应用专用密码的服务也可经 IMAP 接入（主文档 §21.2 风险 9）。

## D.7 模型端点

生成端点按本人选定的生成协议调用（主文档 §8.1，对照表见下）；判断端点按协议分适配器（主文档 §8.8），本版内置原生判断接口 `system-one` 与自建服务的通用协议 `probability-judgment/1`。端点由用户提供。以下结论由 v0.2.0 的 spike 与本机升级验证写回这里（主文档 §20.4、§21.3）：

| 项 | 写回什么 | 状态 |
|---|---|---|
| `SPIKE-STRUCT` | 被测生成端点的类别（本机推理服务、外部托管服务）、对 JSON Schema 结构化输出的支持方式、内置模板的通过情况 | 待本版证实 |
| `SPIKE-LOGPROB` | 被测端点是否返回首个输出 token 的对数概率、换算后的排序质量、`chat-logprobs` 是否开放 | 换算路径已在对话端点替身上验证（主文档 §8.8）；真实端点与排序质量待本机升级验证 L8，`chat-logprobs` 在此之前不开放 |
| `SPIKE-CLS-BATCH` | 被测分类端点的时延分布与批量上限，默认值是否调整 | 超时、超限、批量的处置已在分类端点替身上验证（主文档 §8.8）。`system-one` 在官方接口上做过一次冒烟（3 道中文题一批，`jev-latest` → `jev-1.14.0`）：冷调用约 9.7 秒（含建立连接，贴近 `timeout_ms` 默认的 10000），热调用约 0.2 秒；时延分布与默认值待本机升级验证 L8 |

**`system-one` 的已知实现**（2026-11 核对官方文档）：

| 项 | 内容 |
|---|---|
| 服务 | TypeSafe 的 System One 接口，模型 Jev；文档 `https://docs.typesafe.ai/llms.txt` |
| 预填值 | 地址 `https://api.typesafe.ai/v1`，模型 `jev-latest`（别名，响应里给实际版本，如 `jev-1.14.0`；需要固定版本时填版本号） |
| 经网关接入 | 地址改成网关的接口根（如 `http://<网关>/v1`），模型名按网关的命名（如 `typesafe/jev-latest`） |
| 限制 | 题数不设上限；每请求 64k token（state 加全部题）、每题 32k token；请求体至多 32 MiB；限流按组织计，超出回 429，可带 `retry-after`；过载回 529 |
| 地区 | 官方接口对部分地区回 451（`Typesafe is not available in your region.`），内核记 `region_unavailable`，"测试连接"提示改用可访问的网关地址或代理 |
| 超时 | 冷调用约 9.7 秒，Web 新配时 `timeout_ms` 预填 30000 |

**生成协议与它们对应的接口**（2026-11 核对官方文档）：

| 协议 | Web 显示名 | 对应的接口 | 本版的取法 |
|---|---|---|---|
| `chat-completions` | OpenAI Chat Completions | OpenAI Chat Completions，及讲同一形状的本机推理服务与网关 | 见主文档 §8.1；裸根地址默认补 `/v1` |
| `responses` | OpenAI Responses | OpenAI Responses API（`/v1/responses`） | `instructions` 放系统段，`input` 放用户段，`store: false`；裸根地址默认补 `/v1` |
| `messages` | Anthropic Messages | Anthropic Messages API（`/v1/messages`），及讲同一形状的网关 | 版本头 `anthropic-version: 2023-06-01`，密钥放 `x-api-key`；`max_tokens` 固定 16384；输出工具名 `output`；裸根地址默认补 `/v1` |
| `generate-content` | Google Gemini 原生 | Google Gemini 原生 API（`/v1beta/models/{model}:generateContent`），及讲同一形状的网关 | 密钥放 `x-goog-api-key`；`systemInstruction` 放系统段，`contents` 放用户段，`generationConfig` 设 `responseMimeType: "application/json"` 与 `responseJsonSchema`；响应过滤 `thought: true` 思考段，读取 `usageMetadata`，安全拦截或空候选报错；裸根地址默认补 `/v1beta`（已带 `/v1` 或 `/v1beta` 原样保留） |

**`responses` 协议的思考强度与输出上限（实测，2026-11-27，经一个自建网关调用一个外部托管的推理模型）**：`reasoning.effort` 透传到上游并生效，设 `low` 后单次输出由不设时的上千到数万 token 降到约 235–1091 token、3.7–11.9 秒；`max_output_tokens` 被上游静默丢弃（请求上限 64 时仍输出 1091 token、状态 `completed`），内核因此不发它。

**消息接口里结构化输出与思考的处理**。依据：[Thinking](https://platform.claude.com/docs/en/build-with-claude/thinking)、[Thinking in tool and multi-turn workflows](https://platform.claude.com/docs/en/build-with-claude/thinking-tool-workflows)、[Define tools](https://platform.claude.com/docs/en/agents-and-tools/tool-use/define-tools)、[Claude Haiku 5.5 迁移指南](https://platform.claude.com/docs/en/models/haiku-5-5/migration-guide)。

- 显式开启的手动思考（`thinking: {type: "enabled"}`）不接受强制工具调用（`tool_choice` 为 `any` 或指名工具），会返回错误。内核因此不带 `thinking` 字段。
- Claude 5 系列多数模型默认开着自适应思考。自适应思考下，Claude Haiku 5.5 等模型接受强制工具调用，回复直接从工具调用开始，不带思考块；Claude Opus 5.5、Sonnet 5.5、Fable 5.1/5.2、Mythos 5.1/5.2 对强制工具调用一律返回 400。这几种模型请选另一种协议（经网关时选网关的对话补全或响应接口），"测试连接"会显示 400 和端点给的原因。
- 内核按块的 `type` 取结果，不按位置：`thinking`、`redacted_thinking` 与工具调用前的 `text` 块都忽略，只取名为 `output` 的 `tool_use` 块的 `input`。`stop_reason` 为 `max_tokens` 时按截断处理，不使用可能不全的工具参数。
- 不用消息接口的 JSON 输出（`output_config.format`）：它也是原生方式，但网关对这个字段的转发支持不一，工具调用的兼容面更广。

**经网关接入时选哪种协议**。网关在对话补全接口与消息接口之间转换时，`response_format` 没有对应字段，结构化约束会丢掉，思考内容也可能混进正文；这正是"起草建议的输出不合格"的常见原因。选网关对外讲的、与上游模型原生一致的接口：

- 上游是 Claude 模型、网关对外提供 `/v1/messages`（New API、Magpie 这类网关都提供）：选「Anthropic Messages」，地址填网关的 `…/v1`。上游模型对强制工具调用返回 400 时（见上），改选「OpenAI Chat Completions」或「OpenAI Responses」并确认网关为它保留结构化约束。
- 上游是 OpenAI 模型：选「OpenAI Responses」或「OpenAI Chat Completions」。
- 上游是 Gemini 模型（如 `gemini-4-hydrogen`）：选「Google Gemini 原生」，官方地址填 `https://generativelanguage.googleapis.com/v1beta`（或只填根域名，自动补 `/v1beta`），经 New API 等网关时填网关根地址或 `…/v1beta`（`…/v1` 亦可）。
- 本机推理服务一般只讲对话补全接口：选「OpenAI Chat Completions」。

无论选哪种，先点"测试连接"：它用起草建议模板的真实约束发一次请求，结论写明协议与原生结构化输出方式；不合格时写明返回内容的形态。

自建的分类服务讲 `probability-judgment/1` 即可接入；仓库里用于验收的分类端点替身（同时讲两种协议）可作参照（主文档 §18）。

## D.8 来源原文：各来源的取法

账本保存来源事件的完整原文，来源程序不截断（主文档 §6.10、§9.1、§9.2）。下表是各内置来源在工作台能力迭代之前的截断点、本版的取法，以及本版仍取不到的部分。"之前"一列同时说明升级前落盘的事件为什么标为"可能已截断"。

| 来源程序 | 之前 | 本版的取法 | 仍取不到的 |
|---|---|---|---|
| `apple-pim-source`（邮件） | 正文按字节截到 16 KiB，没有截断标记；只取主题、发件人、时间、正文与两个线程头 | `mail-cli get` 取正文全文进 `detail`；信头进 `headers`，附件进 `attachments`；正文是 HTML 时原样进 `original`。优先用工具给出的结构化字段；工具只给原始邮件时，适配器用标准库解析信头与 MIME 结构，不自写解析器 | 原始邮件经 `--include-source` 取得（`MEAS-MAIL-THREAD`）：信头取自它；HTML 只从它解出而工具给了纯文本正文时，`detail` 用工具的正文，HTML 进 `original` |
| `mail-himalaya` | 同上，16 KiB；只请求三个线程头 | `message read --preview` 的正文不截断；用 `-H` 逐个请求一组固定的信头（发件人、收件人、抄送、回复地址、日期、主题、Message-ID、`In-Reply-To`、`References`、列表头、内容类型） | 全部信头、HTML 原文与附件清单要 `message export --full`，它会把信置为已读（D.3 `MEAS-MAIL-AR`），所以不用：`original` 与 `attachments` 以 `partial` 自报，信封里的 `has_attachment` 只用来写明"有附件、未取清单" |
| `github-source` | 摘要截到 200 个字符，正文截到 4000 个字符；正文不超过 200 个字符时不带 `detail` | 正文全文进 `detail`（Markdown 本身就是原文，不另给 `original`），总是带；`summary` 仍是前 200 个字符；作者、标签、状态、仓库与编号进 `headers` | — |
| `rss-source` | 标题与作者截到 300、摘要 400、正文 4000 个字符，末尾加省略号 | 条目正文（全文字段，没有则取描述）转成文本进 `detail`，HTML 原样进 `original`；标题与作者不截；`summary` 仍可截短；条目的附带文件进 `attachments`（只有地址、类型与大小，不支持取回） | 订阅源本身只给摘要时取不到全文，这是对方的限制，不算 `partial` |
| `calendar`、`apple-pim-source`（日历） | 描述不截断 | 不变；起止时间、地点、组织者、参与者与状态进 `headers` | — |
| `apple-pim-source`（提醒事项） | 备注不截断 | 不变；列表、到期日与优先级进 `headers` | — |
| `http-json` | 字段按映射原样取，不截断 | 不变；被映射的那一条 JSON 原样进 `original` | — |
| `dir-watch` | 事件只有路径、修改时间与大小 | 不变。事件说的是"文件变了"，原文就是文件本身，留在原处，`link` 指向它；不把文件内容读进账本 | 不适用 |
| webhook 的字段映射 | 映射没写 `detail` 时，原始 payload 只在接收记录里，30 天后清除 | 请求体作为事件原文的 `original` 永久保存（主文档 §9.5） | — |
| 对话捕获 | 对话增量全文在 `detail` | 不变 | — |
| 仓库之外的来源脚本与转换脚本 | 无法盘点 | 契约要求不截断，由脚本作者自查；取不到全文时自报 `content` | — |

内核一侧与原文有关的上限，只有整条拒收或整次失败，没有截取：

| 上限 | 值 | 超过时 |
|---|---|---|
| 单条事件的原文 | `max_source_event_mb`，默认 16 | 这一行拒收，原因 `event_too_large`；其余事件照常 |
| 一次拉取的 stdout | `max_source_output_mb`，默认 32 | 上限内已解析的事件落盘，游标不动，按临时失败计；来源程序应按字节分批（主文档 §9.2）；内核不把这个值传给来源程序，邮件适配器按自己的 `config.max_output_mb`（默认 32）分批，调过 `max_source_output_mb` 时要写成同一个数 |
| 一条事件的聚合消息 | 200 条 | 这一行拒收；来源程序应拆成多条事件 |
| webhook 请求体 | `max_webhook_body_mb`，默认 1 | 回 413，不落盘 |
| 取回的单个附件 | 32 MiB | 取回失败，清单不变 |

送给模型或 Agent 时的裁剪不在此列：它们只作用于一次调用，不改账本（主文档 §8.4、§14.14）。其中判断端点每题 8000 个字符、生成端点 24000 个字符、外发范围为摘录时正文前 500 个字符、转给执行者的挂靠消息每条 2000 个字符，都是调用一侧的预算。

**HTML 转文本**由来源程序共用的一个包完成，库的选定结论写在主文档 §18。转换要求：链接保留地址，列表、引用与表格保留结构，不执行脚本、不取远程资源；转换失败时 `detail` 留空、`original` 照常保存，并以 `partial` 自报。

**接入声明**（`source.yaml`）新增可选的 `content` 段：

```yaml
content:
  attachments: fetch      # 可选：程序支持 fetch 模式，按句柄取回附件（主文档 §9.2）
```

**实测结论**（`MEAS-RAW-MAIL`、`MEAS-RAW-ATTACH` 证实后写在这里）：尚无。
