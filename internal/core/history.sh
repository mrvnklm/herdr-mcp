# Prints the end of one Claude Code conversation as compact JSON lines.
# $1 pid of the running Claude, $2 bytes to read from the end, $3 jq filter.
# Constant text: History passes every value as an argument, none is spliced in.
set -o pipefail
jq=/usr/bin/jq
[ -x "$jq" ] || { echo "$jq is missing there" >&2; exit 10; }
# Claude Code keeps one file per running process with its current session id.
session=$("$jq" -r '.sessionId // empty' "$HOME/.claude/sessions/$1.json" 2>/dev/null)
case $session in
'' | *[!0-9a-f-]*) echo "this Claude has no session file" >&2; exit 11 ;;
esac
set -- "$2" "$3" "$HOME"/.claude/projects/*/"$session.jsonl"
{ [ $# -eq 3 ] && [ -f "$3" ]; } || { echo "this Claude has no transcript yet, or more than one" >&2; exit 12; }
printf '{"kind":"size","size":%d}\n' "$(wc -c <"$3")"
# The last tail keeps the answer below what one hc call may write.
tail -c "$1" "$3" | "$jq" -Rc "$2" | tail -c 2000000
