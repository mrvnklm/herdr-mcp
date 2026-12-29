# One line of a Claude Code transcript in, at most a few small events out.
# Checked against Claude Code 2.1.358. A line that does not parse, such as the
# first one after tail -c, gives nothing.
def plain:
  if type == "string" then .
  else [.[]? | if .type == "text" then .text elif .type == "image" then "[image]" else empty end] | join("\n")
  end;
def event($at; $kind):
  select(test("\\S")) | {at: $at, kind: $kind, text: .[:4000], more: ([length - 4000, 0] | max)};
# A slash command is stored as tags; show it as the user typed it.
def typed:
  if test("<command-name>") then
    (capture("<command-name>(?<v>[^<]*)</command-name>").v)
    + ((capture("<command-args>(?<v>[^<]+)</command-args>").v | " " + .) // "")
  else . end;

# What programs put into the input or the queue: notifications, other sessions,
# and hc send from another terminal, which Claude Code records as typed.
def automatic:
  test("^\\s*(<(event|task-notification|cross-session-message|agent-message|hc)[ >]|\\[Cross-session )");
# A text that left the queue without being a message to show.
def settled: select(. != "") | {kind: "settled", text: .[:4000]};
def from_user($at; $human):
  if $human and (automatic | not) then typed | event($at; "user") else settled end;

(fromjson | objects
  | select((.isSidechain or .isVirtual) | not)
  | .timestamp as $at
  | if .type == "assistant" then
      .message.content[]?
      | if .type == "text" then .text | event($at; "claude")
        elif .type == "tool_use" and .name != "Poll" then
          .name + ((.input.description? | strings | ": " + .[:200]) // "") | event($at; "tool")
        else empty end
    elif .type == "user" then
      # Reports of subagents and other sessions are user records too; only what
      # a person typed counts as the user.
      .origin.kind as $origin
      | .message.content | plain
      | from_user($at; $origin == "human" or ($origin == null and test("^(<command-name>|<command-message>|\\[Request interrupted)")))
    elif .type == "attachment" and .attachment.type == "queued_command" then
      (.attachment.commandMode == "prompt" and .attachment.origin.kind == "human") as $human
      | .attachment.prompt | plain | from_user($at; $human)
    elif .type == "queue-operation" then
      if .operation == "enqueue" then .content | select(automatic | not) | event($at; "enqueue")
      # Read in the middle of a turn, it follows as an attachment. Until that is
      # written it still counts as waiting, so that it is never missing.
      elif .operation == "remove" and .reason != "absorbed_mid_turn" then .content | plain | settled
      elif .operation == "popAll" then {kind: "empty"}
      else empty end
    # Whatever waits at the end of a turn is taken at once as the next prompt. A
    # queue lost with its process leaves no other trace.
    elif .type == "system" and .subtype == "turn_duration" then {kind: "empty"}
    else empty end)?
