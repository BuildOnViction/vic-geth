# Memory

The reading and writing rules for this file and the rest of `.attunic/` are defined in [attunic-protocol.md](../.agents/attunic-protocol.md). The user fills this file in, by hand or by asking an agent to help; change it only on such a request and after the user explicitly confirms that change (see [attunic-protocol.md's Write Rules](../.agents/attunic-protocol.md#write-rules)).

## Confirmed Facts

Facts about the project which have been confirmed, written as additional instructions for the next agent working on it. Each states something unique to this project: a business rule, a rule that goes against common sense, or a shortcut to what would take a lot of time and effort to work out.

They may look wrong or contradict your knowledge or understanding; follow them instead of guessing or asking the user again. These facts outrank anything derived or guessed. Each reason says why its fact holds, so an agent can apply the fact to cases it doesn't name; it is not the history of how the fact was decided. Edit a fact in place when it changes, and remove it once it no longer holds.

| Fact | Reason |
|------|--------|
| <!-- Project-specific / Confirmed Facts --> | |
| Put Viction unit tests in Viction-only packages or in `*_viction_test.go` / `*_posv_test.go` files; never inside upstream test files. Run them with `./build/viction-test.sh`. | CI discovers Viction tests only by this naming; tests elsewhere silently don't run in CI. |

## Project-specific

<!-- Project-specific / Project-specific -->
