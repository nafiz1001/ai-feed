# ai-feed

ai-feed reads RSS and Atom feeds, asks an AI model to rank the new articles
against your interests, and sends the best ones by email and Telegram. It is one
static binary that a systemd timer, cron or GitHub Actions runs.

Your interests file and the title and summary of each new article go to the AI
provider that you select. With `"provider": "none"`, nothing goes to an AI
provider, and the report has the newest articles, not sorted.

## Build and install

With Nix:

```bash
nix build
install -Dm755 result/bin/ai-feed ~/.local/bin/ai-feed
```

If flakes are not enabled, use `nix-build` in place of `nix build`. For a shell
with the Go tools, use `nix develop`, or `nix-shell` without flakes.

Without Nix, use Go 1.27 or later:

```bash
CGO_ENABLED=0 go build -o ~/.local/bin/ai-feed .
```

## Configure

```bash
mkdir -p ~/.config/ai-feed
cp contrib/config.example.json ~/.config/ai-feed/config.json
cp contrib/interests.example.md ~/.config/ai-feed/interests.md
cp contrib/secrets.env.example ~/.config/ai-feed/secrets.env
chmod 600 ~/.config/ai-feed/secrets.env
```

If you set `XDG_CONFIG_HOME`, use that folder in place of `~/.config` for
`config.json` and `interests.md`.

Then edit the three files. The config file holds no secrets. An unknown key in
it is an error.

| Key | Default | Meaning |
|---|---|---|
| `feeds` | none | List of `name` and `url`. |
| `user_agent` | a Firefox value | User-Agent of the feed requests. Some servers reject clients that are not a browser. If a server rejects the default, try the value of a newer browser. |
| `interests_file` | `$XDG_CONFIG_HOME/ai-feed/interests.md` | Your interests, in your own words. Without `XDG_CONFIG_HOME`, the folder is `~/.config`. |
| `provider` | `anthropic` | `anthropic`, `openai` or `none`. |
| `anthropic.model` | `claude-opus-5-5` | `claude-haiku-5-5` costs less. |
| `anthropic.effort` | `low` | With `claude-haiku-5-5`, try `medium`. Use `""` for a model that does not accept effort, such as Claude Haiku 4.5. |
| `openai.base_url` | `https://api.openai.com/v1` | Any OpenAI-compatible endpoint. |
| `openai.model` | none | Necessary with `openai`. |
| `openai.reasoning_effort` | `""` (not sent) | How much a reasoning model thinks. With Ollama, `"none"` asks for no thinking. |
| `max_items_per_run` | 200 | The newest articles are ranked first. The rest wait. |
| `batch_size` | 20 | Articles in one AI request. Small models need small batches. With a context of 4096 tokens, use 10 or less. Lower it if an answer is cut off. |
| `min_score` | 50 | Lowest score (0-100) that is sent. |
| `top_n` | 20 | Most articles in one report. |
| `max_item_age_days` | 7 | Older articles are ignored. |
| `retention_days` | 180 | How long the database keeps an article. |
| `db_path` | `$XDG_STATE_HOME/ai-feed/ai-feed.db` | SQLite database. Without `XDG_STATE_HOME`, the folder is `~/.local/state`. |
| `notify.email` | off | `enabled`, `host`, `port` (587), `username`, `from`, `to`. |
| `notify.telegram` | off | `enabled`, `chat_id`. |

### Email

Port 465 uses TLS from the start. Other ports use STARTTLS, which only a server
on `localhost` can leave out. If `username` is set, set `SMTP_PASSWORD`. Some
providers need an app password here.

### Telegram

1. Send `/newbot` to [@BotFather](https://t.me/BotFather). Put the token in
   `TELEGRAM_BOT_TOKEN`.
2. Send any message to your new bot.
3. Open `https://api.telegram.org/bot<token>/getUpdates` and copy
   `message.chat.id` to `chat_id`.

## Test

A dry run prints the report. It sends nothing and records nothing. It does call
the AI provider, which can cost money.

```bash
set -a; . ~/.config/ai-feed/secrets.env; set +a
ai-feed --dry-run --verbose
```

### Pull requests

GitHub Actions runs `go vet`, `go test` and `nix build` on each pull request.
The owner's pull requests merge automatically when these checks pass. To hold
one, open it as a draft.

### Ranking quality

This test scores 48 sample articles with a local Ollama model. It reports the
scores outside the accepted range. It is free, and `go test` skips it unless you
set a model:

```bash
AI_FEED_EVAL_MODEL=<model> go test -run TestRankingEval -count=3 -timeout 60m -v .
```

Scores vary between runs, so compare several runs. The Ollama context length
must be large enough for one batch: 16384 tokens for 48 articles without thinking.

| Variable | Default | Meaning |
|---|---|---|
| `AI_FEED_EVAL_MODEL` | none | Ollama model name. |
| `AI_FEED_EVAL_BASE_URL` | `http://localhost:11434/v1` | OpenAI-compatible endpoint. |
| `AI_FEED_EVAL_BATCH_SIZE` | the default `batch_size` | Articles in one request. |
| `AI_FEED_EVAL_REASONING_EFFORT` | `""` (not sent) | Same values as `openai.reasoning_effort`. |
| `AI_FEED_EVAL_DIR` | `testdata/eval` | Folder with `interests.md` and `cases.json`. |

## Schedule

### systemd user timer

```bash
mkdir -p ~/.config/systemd/user
cp contrib/ai-feed.service contrib/ai-feed.timer ~/.config/systemd/user/
systemctl --user daemon-reload
systemctl --user enable --now ai-feed.timer
```

The timer runs daily at 07:00. To read the log:

```bash
journalctl --user -u ai-feed.service
```

A user timer runs only while you are logged in. To run it at other times, use
`loginctl enable-linger`. These units also work on NixOS.

### cron

```cron
0 7 * * * set -a; . "$HOME/.config/ai-feed/secrets.env"; set +a; "$HOME/.local/bin/ai-feed"
```

### GitHub Actions

This runs ai-feed daily without a computer of your own. Use a separate
**private** repo. Your interests, feeds and email address are in it, and its logs
can show reports.

```
config.json
interests.md
.github/workflows/ai-feed.yml   copy of contrib/github-actions.yml
```

1. In `config.json`, set `"interests_file": "interests.md"` and
   `"db_path": "state/ai-feed.db"`. The workflow keeps only the `state` folder
   between runs.
2. Add the secrets that your config needs: `ANTHROPIC_API_KEY`,
   `OPENAI_API_KEY`, `SMTP_PASSWORD`, `TELEGRAM_BOT_TOKEN`. For each one, run
   `gh secret set <name>` in the repo. Do not commit them.
3. Push to the default branch. GitHub runs schedules only from that branch.
4. Start the workflow from the Actions tab. It does a dry run unless you clear
   `dry_run`.

The workflow builds ai-feed at the commit in `ref`. To update ai-feed, change
`ref`.

GitHub can start a run late or drop it. The next run finds the articles that are
still in their feeds and not too old. The database is in the Actions cache, which
GitHub removes after 7 days without a run. Then old scores are lost, and the next
report can repeat articles.

## Behavior

- With `"provider": "none"`, a run sends the `top_n` newest new articles. The
  others wait for the next run. `min_score` and the interests file are not used.
- Each article gets one score. All ranked articles go into the database,
  also those that were not sent. Use their scores to adjust `min_score`.
- If the model skips articles, they are sent to it one more time. If it gives no
  usable answer for a batch, for example a refusal or a cut-off answer, the
  batch is split in two, again and again, so that one article does not block the
  others. If two splits in a row give only failures, the split stops.
- An article without a score is logged and does not go into the database. A
  later run tries it again while it is in its feed and not too old.
- An article in two feeds is sent one time if its ID is a URL, a `tag:` or a
  `urn:`. Other IDs, such as `1234`, count for one feed only.
- If every notifier fails, nothing is recorded and the next run tries again.
  That run calls the AI provider again.
- If one of two notifiers fails, the articles count as sent.
- A feed that fails is logged and the other feeds continue.
- If every feed fails, for example before the network is ready, the run tries
  again four times in about four minutes. Then it stops with exit code 1. A dry
  run does not try again.
- An article without a date never becomes too old. If it stays in a feed longer
  than `retention_days`, it is ranked again.
- Feeds in UTF-8, ISO 8859-1 and windows-1252 are supported.
