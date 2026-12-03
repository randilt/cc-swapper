# cc-swapper

Switch Claude Code between several Claude subscription accounts on macOS without logging in again. It can also switch automatically when the active account gets close to its usage limit, and tells you when it does.

It's small on purpose: Go standard library only, no third-party dependencies, about 1,000 lines (most of it error handling) you can read in one sitting. It runs two programs that ship with macOS: `/usr/bin/security` for the Keychain and `/usr/bin/osascript` for notifications.

> **Read this first: Anthropic's terms.** The [Consumer Terms](https://www.anthropic.com/legal/consumer-terms) forbid "bypassing any of our systems or protective measures" and automated access unless it's explicitly allowed. Using several accounts specifically to get around usage limits, especially with `watch`, could be read as breaking them, and every account involved could be at risk. Switching by hand between accounts you legitimately hold, such as work and personal, is the low-risk use. Your accounts, your call.

## Install

Requires macOS and Go 1.26+.

```sh
go install github.com/randilt/cc-swapper@latest
```

Or build from a clone, so you can read the code first:

```sh
git clone https://github.com/randilt/cc-swapper && cd cc-swapper
go test ./... && go build -o ~/.local/bin/cc-swapper .
```

## Quick start

```sh
cc-swapper add      # 1. save the account you're logged in to now
cc-swapper login    # 2. add each other account: /login inside, then /exit
cc-swapper list -u  # 3. check they're all there
cc-swapper use 2    # 4. switch whenever you hit a limit
```

## Use

```sh
cc-swapper add          # save the account Claude Code is logged in to now
cc-swapper login        # log in to another account and save it (repeat for each one)
cc-swapper list -u      # saved accounts, * = active, with 5-hour and 7-day usage, reset times and login expiry
cc-swapper use 2        # switch by number or by email
cc-swapper next         # switch to the account with the most usage left
cc-swapper rm 3         # forget an account
cc-swapper watch        # auto-switch at 90% (-t 80 for 80%, -i 10m to check less often)
```

`login` opens Claude Code in a throwaway profile, so the account you're on now is never logged out. Inside it, run `/login`, sign in to the account you want to add, then type `/exit`.

After a switch, open `claude` sessions pick up the new account within about 30 seconds. Restart them to be sure. From Claude Code 2.1.333, an open session may ask you to confirm the account change.

**Logins expire.** Each account's login (its refresh token) has a fixed deadline, about a month after you sign in. Renewing the token doesn't move that deadline; only a new sign-in does. `list` shows each deadline, and warns when one is under 7 days away; `watch` sends a notification too. To renew, run `cc-swapper login` and sign in to that same account again. This works for the active account too.

`watch` runs in the foreground. Leave it in a terminal tab, or run `nohup cc-swapper watch >~/cc-swapper.log 2>&1 &`.

## How it works

- Claude Code keeps its login in the Keychain item `Claude Code-credentials`. It records which account is logged in under the `oauthAccount` key in `~/.claude.json`.
- cc-swapper keeps every saved account in its own Keychain item, `cc-swapper`. Nothing secret is written to disk.
- **Switching:**
  1. Takes Claude Code's own lock files (`~/.claude.lock` and `~/.claude.json.lock`) so a running session can't write its token back mid-swap.
  2. Saves the outgoing account's current token, which Claude Code may have renewed since it was stored.
  3. Writes the new account's token into Claude Code's Keychain item.
  4. Replaces only `oauthAccount` in `~/.claude.json`. Every other byte stays the same, and a copy of the previous file is kept as `~/.claude.json.cc-swapper.bak`.
- **Usage checks:** `list -u`, `next` and `watch` call the same usage endpoint Claude Code uses, once per account. Expired tokens of saved, inactive accounts are renewed and saved straight away. The active account's token belongs to Claude Code and is never renewed by cc-swapper.

## Caveats

- **Undocumented interfaces:** the token, usage and lock-file details aren't documented by Anthropic; they were read from the Claude Code binary (2.1.326). An update can break them. cc-swapper fails loudly instead of guessing.
- **Environment overrides:** `ANTHROPIC_API_KEY`, `ANTHROPIC_AUTH_TOKEN` and `CLAUDE_CODE_OAUTH_TOKEN` take priority over the swapped login. Unset them.
- **Don't run `/logout` to switch.** It may revoke that account's saved token. Use `cc-swapper login` to add accounts.
- **Long secrets:** like Claude Code itself, a secret too long for `security`'s 4 KB stdin line is passed as an argument. Other local users can see it in `ps` for a few milliseconds.
- **Removing an account:** `rm` only forgets it locally. Sign out of that session at claude.ai to revoke it.
- **Testing:** `CC_SWAPPER_KEYCHAIN_TEST=1 go test ./...` also runs a real Keychain round trip on a throwaway item.

## Uninstall

```sh
security delete-generic-password -s cc-swapper -a accounts   # forget every saved account
rm "$(command -v cc-swapper)"
```

The account Claude Code is logged in to at that moment stays logged in.
