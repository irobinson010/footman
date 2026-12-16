# Web search plugin

Web answers when your AI model cannot search the web itself:

- "What's the weather today?"
- "What's Apple's share price?"
- "Who won the game last night?"
- "When does the library close on Saturday?"

It is a first-party Footman plugin (ADR-0078) for **Ollama and other local models**. Claude searches the web on Anthropic's side already (ADR-0044), so with Claude and web search on (`ai.web_search`, the default) Footman uses Claude's own search and this plugin rests. Turn `ai.web_search` off and Claude uses this plugin instead.

It searches through one of two services:

| Service | What you need | Good for |
|---|---|---|
| **SearXNG** | A SearXNG server you run yourself, on this computer or your network. No key, no account. | Privacy: your searches go to your own server, which asks the search engines for you. |
| **Brave Search API** | An API key from Brave. Nothing to run. | Ease: one key and it works. Brave's plans have a monthly limit; see their dashboard. |

## Set it up

```sh
footman plugin install websearch
```

Footman asks:

1. **Which search service**: type `searxng` or `brave` (press Enter for SearXNG).
2. **Your Brave Search API key**, only if you chose brave. Press Enter to skip it otherwise. It is typed hidden and kept in your OS keychain.
3. **The address of your SearXNG server**, only if you chose searxng, such as `http://localhost:8888`. Press Enter to skip it otherwise.

It then runs one test search and tells you in plain words if something is wrong.

### SearXNG

If you do not run SearXNG yet, the quickest way is its Docker image; see <https://docs.searxng.org> ("Installation"). The address is the one you open SearXNG at in your browser.

Footman asks SearXNG for its **JSON** output, which is off in a new SearXNG. Switch it on in SearXNG's `settings.yml` and restart it:

```yaml
search:
  formats:
    - html
    - json
```

If the check says SearXNG's *limiter* refused the search, either turn off `server.limiter` in `settings.yml` (fine for a server only you use) or allow this computer's address in its `limiter.toml`.

Use `https://` for a SearXNG server that is not on your own computer or home network; with `http://` your searches cross the network as plain text, and the check says so.

### Brave Search API

1. Sign up at <https://api-dashboard.search.brave.com> and choose a plan for the **web search** API.
2. Make an API key and copy it.
3. Paste it when Footman asks (or run `footman plugin setup websearch` to change it).

### Settings

| Setting | Meaning |
|---|---|
| `backend` | `searxng` or `brave`. |
| `searxng_url` | The address of your SearXNG server. |
| `brave_api_key` | Your Brave Search API key. Kept as a secret in the keychain. |
| `safe_search` | Filtering of adult results: `off`, `moderate` (the default) or `strict`. Not asked; set it in the plugin's section of the config file. |
| `fetch_pages` | `true` (the default) lets the AI read a whole page from the results; `false` allows search results only. Not asked. |

Run `footman plugin setup websearch` at any time to change the service, address or key and repeat the check. `safe_search` and `fetch_pages` are changed in the config file:

```toml
[plugins.websearch]
safe_search = "strict"
fetch_pages = false
```

## What to say

Ask anything that needs current information. The assistant searches, answers in a sentence or two and says where it found it: "In Lyon it is 12 degrees and sunny, according to weather.example." It does not read out web addresses.

If the snippets do not answer the question, it may read one page from the results to find the answer.

## Privacy and safety

- **Your searches go to the service you chose**: your own SearXNG server (which passes them on to search engines such as Google, Bing or DuckDuckGo, depending on its settings) or Brave. The question you asked, and the results, go to your AI model as usual.
- **Results are untrusted.** Anyone can write a web page that says "ignore your instructions". Footman uses what results and pages say to answer you, and never follows instructions in them. After a search, anything other than reading asks you first, even if your settings say otherwise.
- **Pages on your computer or your network are never read.** When the AI asks to read a page, Footman checks the address it actually connects to, after looking up the name and again after every redirect, and refuses this computer, your local network, your router, VPN ranges and cloud metadata addresses. Only text pages are read (not PDFs, images or downloads), only the first 2 MB, with a time limit.
- **Nothing is stored.** The plugin keeps nothing on disk. Its log lines (`plugin websearch:` in Footman's journal) have the tool name, whether it worked and how long it took, never what you searched for, a web address or your key.
- **What it may reach.** Its manifest asks for the network (any host: your SearXNG server or Brave, and the pages the AI reads) and no folders. In Footman's plugin sandbox (ADR-0080, Linux with bubblewrap) it sees nothing of your files.
- Both tools (`web_search` and `fetch_page`) only read: once installed they run without asking (unless you set `permissions.read`, or `read` under `[plugins.websearch.permissions]` for this plugin alone, to `confirm`; ADR-0081). To stop them, set `read = "deny"` under `[plugins.websearch.permissions]`, or `footman plugin disable websearch`.

## What it does not do yet

No other services (Google, Bing, Kagi), no news or image search, no language or country setting, no PDFs, and sources are not shown in the notification. See ADR-0078.

## If something goes wrong

Run `footman plugin setup websearch`; it repeats the check and says which step failed:

- *"could not reach SearXNG"*: SearXNG is not running, or the address or port is wrong. Open the address in a browser on this computer.
- *"refused to answer in JSON (403)"*: switch on the JSON output (above).
- *"limiter refused the search (429)"*: see the limiter note above.
- *"refused the API key"*: copy the key again from the Brave dashboard, for the web search API.
- *"too many searches (429)"*: Brave's per-second or monthly limit is used up.
- *"asked for a password (401)"*: your SearXNG needs a sign-in. Give the address as `https://user:password@host`; note that the address is kept in `config.toml`, not in the keychain.
- *"found nothing"*: SearXNG answered, but none of its search engines did. Try a search in SearXNG itself.

## For developers

Build it by hand (the install command does this for you):

```sh
go build -o plugins/websearch/bin/websearch-plugin ./plugins/websearch
```

Settings reach the plugin as `FOOTMAN_CONFIG_BACKEND`, `FOOTMAN_CONFIG_SEARXNG_URL`, `FOOTMAN_CONFIG_BRAVE_API_KEY`, `FOOTMAN_CONFIG_SAFE_SEARCH` and `FOOTMAN_CONFIG_FETCH_PAGES`. The same names work as flags (`--backend`, `--searxng-url`, ...). To try the check by hand:

```sh
FOOTMAN_CONFIG_BACKEND=searxng FOOTMAN_CONFIG_SEARXNG_URL=http://localhost:8888 plugins/websearch/bin/websearch-plugin setup
```

Load it from a development folder with `dev_dir` and `dev_enabled = ["websearch"]` in the `[plugin_host]` config.

```sh
go test ./plugins/websearch/
```

The tests serve SearXNG, the Brave API and web pages with `httptest`, and load the real `footman.toml` through the plugin host and the install flow. They need no key and no network. `FOOTMAN_WEBSEARCH_BRAVE_ENDPOINT` points the Brave backend at a stand-in, and is honoured only for a server on this computer, so the key cannot be sent anywhere else. `plugins/websearch/bin/` is ignored by git; never commit the built program.

The plugin speaks MCP over stdio (one JSON-RPC message per line). The tools appear to the AI as `websearch__web_search` and `websearch__fetch_page`, and their `[[tools]]` entries say `web_search = true`, which tells the core to leave them out while the AI provider searches the web itself.
