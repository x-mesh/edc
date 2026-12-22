## Search, diagnosis and session analysis (edc)

Use edc for code search instead of mgrep or another semantic-search CLI, and for host and network checks instead of chaining curl, dig, openssl, ss, lsof, ps, or systemctl. In agent tool calls, pass a query as one quoted argument, give explicit paths, and add `--json -` where this block shows it. Run `edc help <command>` for other options. The commands in this block read the host and do not change it, except that `edc search` writes its model and index cache. The network checks connect to the target that you name, `edc search --web` sends the query to a search service, and `edc ai history --group` runs over SSH on the hosts of an inventory group.

### Search

- Search code by meaning: `edc search --json -m 10 '<question in plain words>' [path...]`. The first argument is the whole query and every later argument is a path. Put `--` before a query that starts with `-`.
- It runs locally with an English MiniLM model, so write the query in English. It calls no cloud service after the model is installed. Without a terminal and without the model, it fails with a message that names `edc search index init --yes`; that command downloads the model and ONNX Runtime from Hugging Face and GitHub, so ask the user before you run it.
- The first search of a directory embeds every file and can take minutes in a large repository. Later searches embed only the files that changed. Progress goes to stderr.
- Search JSON: `{schema_version, method, query, scopes, complete, skipped_files, results: [{path, start, end, score, snippet}]}`. `start` and `end` are line numbers. Exit code 0 means results, 1 means none, 2 means an error or `complete: false`.
- Search exact text with `edc grep --code -n '<text>' <path>` (`-E` regex, `-i` ignore case) and file paths with `edc grep -f '<name>' <path>`. Always pass `--code` or `-f` and a path: when stdin is a pipe, `edc grep <pattern>` reads stdin.
- Filter logs with `edc grep --level error --since 30m <file>`, `--status 5xx` for access logs, and `--last 20` for the newest matches. This output is text.
- Search the web with `edc search --web --json -m 5 '<query>'` only when the answer is not in the repository. It sends the query to an outside service and can spend credits. Without a configured search-mesh gateway, it returns only a DuckDuckGo URL and `results: []`.

### Diagnosis (read only)

- Network path: `edc doctor --json - <host|URL>` checks DNS, TCP, TLS, and HTTP at once. Check one layer with `edc dns lookup --json - <host>`, `edc tcp check --json - <host:port>`, `edc tls check --json - <host:port>`, or `edc http check --json - <URL>`.
- This host: `edc check --json -` scans for what is broken now. `edc events --json - --since 6h` lists kernel, systemd, and macOS jetsam and panic signals. `edc changes --json - --since 24h` lists package, /etc, and service changes on Linux.
- Processes and services: `edc listen --json -` for listening sockets, `edc proc --json - <pid|name>`, `edc svc --json - [unit]`, `edc jobs --json -` for scheduled jobs, and `edc ctr --json - [container]` for Docker.
- Diagnosis JSON: `{schema_version, tool, run, target, host, results: [{probe, status, summary, metrics, error, next}], summary: {pass, warn, fail, skip}}`. `status` is pass, warn, fail, or skip, and `next` is a follow-up command. Exit code 1 with JSON means at least one result is `fail`: that is the state of the host, not an edc error. Exit code 1 with empty stdout means the named process, unit, or container does not exist, and stderr says why. Exit code 2 means a usage error.
- Do not run commands that change the host (`edc route`, `edc disk`, `edc change`, `edc remote`) or capture traffic (`edc capture`, `edc trace`) unless the user asks.

### Agent sessions (edc ai history)

- When asked why a past Claude Code or Codex session was slow, serial or failing, do not parse `~/.claude/projects` or `~/.codex/sessions` jsonl by hand. This analysis reads those local files only and sends nothing out.
- Find the session: `edc ai history --json -`. Analyze it: `edc ai history <session> --check <kind> --json -`, where kind is `parallel`, `waits`, `failures`, `events`, or `all`. Open one turn: `edc ai history <session> --turn <n> --json -`.
- History JSON: `{schema_version, status, summary, findings: [{kind, level, text, evidence: [{file, line, turn, step}], next}]}`. `level` is ok, warn, or fail. `status` is ok, partial, or error. `next` holds follow-up commands.
- A finding whose text says "not judged" means the record cannot answer that question. Do not read it as ok.
- Exit code 0 means no fail finding. Exit code 1 with JSON means a fail finding: that is the state of the session, not an edc error. Exit code 2 means a usage error, an unknown session, or an unreadable record.
