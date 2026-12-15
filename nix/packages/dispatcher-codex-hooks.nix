# A Codex hooks file (hooks.json) that installs the dispatcher's messaging
# hook for sessions on a person's own machine (ADR 0049, ADR 0148 slice C9),
# for putting at $CODEX_HOME/hooks.json (~/.codex/hooks.json) or merging into
# the one there. It holds no secret and no address: Codex has no settings of
# its own for a hook's environment, so DISPATCHER_URL, DISPATCHER_TOKEN and
# DISPATCHER_PLACE are exported in the shell Codex starts from (see
# adapters/codex/README.md).
#
# This mirrors adapters/codex/dispatcher.hooks.json, with the hook called by
# its store path so that it does not depend on PATH and stays at the same pin
# as the binary. Change one, change the other (a test of
# cmd/dispatcher checks the example against the image's hooks and this
# file's parts against the example's). Codex asks a person to trust a hook
# the first time it sees it, and again when its command changes: a new store
# path after an update is asked about again (`/hooks`).
{
  lib,
  writeText,
  dispatcher,
}:

let
  exe = lib.getExe dispatcher;
  # The hook is held under 4 seconds (2 at SessionEnd) by its own deadline,
  # which Codex's timeout must leave a second beyond.
  hook = {
    type = "command";
    command = "${exe} hook codex";
    timeout = 5;
    # What it hands a session is never cut.
    additionalContextLimit = 0;
  };
  always = [ { hooks = [ hook ]; } ];
in
writeText "dispatcher-codex-hooks.json" (
  builtins.toJSON {
    hooks = {
      SessionStart = always;
      UserPromptSubmit = always;
      PostToolUse = always;
      Stop = [
        {
          hooks = [
            (builtins.removeAttrs hook [ "additionalContextLimit" ])
          ];
        }
      ];
      # It adds nothing at PostCompact: it says the compaction.
      PostCompact = [
        {
          hooks = [
            (builtins.removeAttrs hook [ "additionalContextLimit" ])
          ];
        }
      ];
      SessionEnd = [
        {
          hooks = [
            (
              (builtins.removeAttrs hook [ "additionalContextLimit" ])
              // {
                timeout = 3;
              }
            )
          ];
        }
      ];
    };
  }
)
