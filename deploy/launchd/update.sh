#!/bin/sh
# 在 macOS 上把 LaunchAgent 跑着的 apa 换成新二进制（设计 §16.5 升级不改写已有数据）。
# 用法：deploy/launchd/update.sh <新二进制>
#   新二进制同目录有 hosted-reader（托管文档与 AGENTS.md 的只读读取器）时一并装到主程序旁边；没有时警告，内核退回按 PATH 找。
#   本检出的 plugins/ 按版本装到 <安装目录>/../share/apa/plugins/<版本>-<短 commit>/，已有的宿主插件链接切过去（见下文）。
#   环境变量（都有默认值）：APA_HOME（~/.apa）、APA_LAUNCHD_LABEL（info.xiaohei.apa）、
#   APA_INSTALL（~/.local/bin/apa）、APA_SIGN_ID（同 APA_LAUNCHD_LABEL）、APA_FORCE=1 跳过"有在跑的任务"检查。
# 步骤：重启前确认没有在跑或排队的运行 → 备份账本、旧二进制、旧 hosted-reader 与主机声明目录 → 记下账本序号与阶段分布 →
#       拷贝新二进制、以固定标识重签 → 原子替换 → 宿主插件按版本安装并切换已有链接 → kickstart → 核对 PID、版本与账本前后对比 →
#       只留最近 keep_backups 份 update-* 备份 → 打印回退命令（二进制、hosted-reader 与声明目录一起换回：
#       旧二进制严格解码声明，读不了新版本加了字段的声明文件，只换二进制会拒绝启动）。
#
# 为什么重签：本地 go build 出来的是 ad-hoc 签名，标识是 a.out、每次构建 cdhash 都变；macOS 的隐私授权（如"可移除宗卷"）
# 按签名记，换一次二进制授权就对不上，Agent 运行在外置盘上时会以退出码 126 失败。以固定标识和只认标识的指定要求重签后，
# 授权给一次就长期有效。
# 注意：重签的是拷贝出来的临时文件，再原子改名替换。不要对正在运行的那个文件就地重签：系统会判它签名失效并立即杀掉进程，
# 之后只能 kickstart 拉起。
set -eu

new=${1:?usage: update.sh <new apa binary>}
home=${APA_HOME:-$HOME/.apa}
label=${APA_LAUNCHD_LABEL:-info.xiaohei.apa}
install=${APA_INSTALL:-$HOME/.local/bin/apa}
sign_id=${APA_SIGN_ID:-$label}
ledger=$home/ledger.db
stamp=$(date +%Y%m%d-%H%M%S)
backup=$home/backup/update-$stamp
# 保留的 update-* 备份份数（含本次）。只清本脚本生成的 update-*，$home/backup 下别的目录（手工备份）不动。
keep_backups=10

# 列出并删除最近 keep_backups 份以外的 update-* 备份；目录名里的时间戳定宽，字典序即时间序。本次的 $backup 永不删除。
prune_backups() {
	old=$(for d in "$home"/backup/update-*; do [ -d "$d" ] && [ "$d" != "$backup" ] && echo "$d"; done | sort -r | tail -n +"$keep_backups")
	[ -n "$old" ] || return 0
	echo "--- pruning update backups beyond the newest $keep_backups"
	echo "$old" | while IFS= read -r d; do du -sh "$d"; done
	echo "$old" | while IFS= read -r d; do rm -rf "$d"; done
}

q() { sqlite3 -cmd ".timeout 5000" "file:$ledger?mode=ro" "$1"; }
snapshot() {
	echo "max_seq $(q 'select max(seq) from eventlog_event')"
	q "select 'phase', phase, count(*) from items group by phase order by phase"
}

[ -x "$new" ] || { echo "not executable: $new" >&2; exit 2; }
"$new" version >/dev/null

busy=$(q "select count(*) from outcall_run where state in ('running','queued')")
if [ "$busy" != 0 ] && [ "${APA_FORCE:-}" != 1 ]; then
	echo "$busy runs are running or queued; wait for them or set APA_FORCE=1" >&2
	q "select id, category, target, state from outcall_run where state in ('running','queued')" >&2
	exit 1
fi

mkdir -p "$backup"
chmod 700 "$backup"
sqlite3 -cmd ".timeout 5000" "$ledger" ".backup '$backup/ledger.db'"
[ ! -e "$install" ] || cp -p "$install" "$backup/apa"
old_reader=$(dirname "$install")/hosted-reader
[ ! -e "$old_reader" ] || cp -p "$old_reader" "$backup/hosted-reader"
decls=$home/declarations
[ ! -d "$decls" ] || cp -Rp "$decls" "$backup/declarations"
snapshot >"$backup/before.txt"
old_pid=$(launchctl list | awk -v l="$label" '$3 == l { print $1 }')

tmp=$install.new
cp "$new" "$tmp"
chmod 755 "$tmp"
codesign -f -s - -i "$sign_id" -r="designated => identifier \"$sign_id\"" "$tmp"
mv -f "$tmp" "$install"
codesign -dv "$install" 2>&1 | grep '^Identifier='
# 读取器随主程序发行，内核先找主程序同目录（cli/serve readerArgv）；它会读外置盘上的检出，同样以固定标识重签。
reader=$(dirname "$new")/hosted-reader
if [ -x "$reader" ]; then
	rtmp=$(dirname "$install")/hosted-reader.new
	cp "$reader" "$rtmp"
	chmod 755 "$rtmp"
	codesign -f -s - -i "$sign_id.hosted-reader" -r="designated => identifier \"$sign_id.hosted-reader\"" "$rtmp"
	mv -f "$rtmp" "$(dirname "$install")/hosted-reader"
else
	echo "warning: no hosted-reader beside $new; AGENTS.md and hosted material reads need it on PATH" >&2
fi
# 宿主插件随二进制按版本安装：把本检出的 plugins/ 拷到 <安装目录>/../share/apa/plugins/<版本>-<短 commit>/，
# 再由各宿主的 install.sh --if-linked 把已有的插件链接切过去（没装该宿主插件的机器链接不动），
# 切过的链接记到 links，供 apa doctor 核对；只留最近 keep_plugins 份。
plugins_src=$(cd "$(dirname "$0")/../.." && pwd)/plugins
tag=$("$new" version | sed -n 's/.*"version":"\([^"]*\)","commit":"\(.\{1,7\}\).*/\1-\2/p')
keep_plugins=3
plugin_root=
if [ -d "$plugins_src" ] && [ -n "$tag" ]; then
	mkdir -p "$(dirname "$install")/../share/apa/plugins"
	plugin_root=$(cd "$(dirname "$install")/../share/apa/plugins" && pwd -P)
	pdir=$plugin_root/$tag
	rm -rf "$pdir.new"
	cp -R "$plugins_src" "$pdir.new"
	rm -rf "$pdir"
	mv "$pdir.new" "$pdir"
	for h in "$pdir"/*/install.sh; do
		[ ! -f "$h" ] || sh "$h" --if-linked "$(dirname "$h")"
	done >"$plugin_root/links"
	ls -dt "$plugin_root"/*/ | tail -n +$((keep_plugins + 1)) | while IFS= read -r d; do rm -rf "$d"; done
	echo "--- plugins installed in $pdir"
	if [ -s "$plugin_root/links" ]; then
		cat "$plugin_root/links"
		echo "Agent plugin links switched: restart the Agent processes that load them"
	fi
else
	echo "warning: plugins not installed (no $plugins_src, or the version of $new is unreadable)" >&2
fi

launchctl kickstart -k "gui/$(id -u)/$label"
sleep 10
new_pid=$(launchctl list | awk -v l="$label" '$3 == l { print $1 }')
snapshot >"$backup/after.txt"

echo "pid $old_pid -> $new_pid"
"$install" version
echo "--- ledger before / after"
diff "$backup/before.txt" "$backup/after.txt" || true
old_max=$(awk '$1 == "max_seq" { print $2 }' "$backup/before.txt")
echo "--- events since seq $old_max"
q "select seq, type, object, coalesce(json_extract(actor, '\$.principal'), '') from eventlog_event where seq > ${old_max:-0} order by seq"
prune_backups
# 回退命令：二进制、hosted-reader 与声明目录换回备份里的那一份（备份时没有的就删掉新装的），再拉起。
rollback="cp -p '$backup/apa' '$install'"
if [ -e "$backup/hosted-reader" ]; then
	rollback="$rollback && cp -p '$backup/hosted-reader' '$old_reader'"
else
	rollback="$rollback && rm -f '$old_reader'"
fi
if [ -d "$backup/declarations" ]; then
	rollback="$rollback && rm -rf '$decls' && cp -Rp '$backup/declarations' '$decls'"
else
	rollback="$rollback && rm -rf '$decls'"
fi
cat <<EOF
--- rollback
$rollback && launchctl kickstart -k gui/\$(id -u)/$label
(ledger snapshot: $backup/ledger.db; restoring it drops every event recorded after it)
EOF
if [ -n "$plugin_root" ] && [ -s "$plugin_root/links" ]; then
	echo "(Agent plugins: the previous installs stay in $plugin_root; re-point with sh $plugin_root/<version>/<harness>/install.sh --if-linked)"
fi
