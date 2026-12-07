<div align="center">

<img src="assets/icon.png" width="96" alt="Torrent Checker icon">

# Torrent Checker

**Find out whether a torrent will actually download before it sits in your client at 0% forever.**

[![Latest release](https://img.shields.io/github/v/release/notmazidzomader/torrent-checker?label=download&color=17895B)](https://github.com/notmazidzomader/torrent-checker/releases/latest)
[![Downloads](https://img.shields.io/github/downloads/notmazidzomader/torrent-checker/total?color=1B2430)](https://github.com/notmazidzomader/torrent-checker/releases)
[![Build](https://github.com/notmazidzomader/torrent-checker/actions/workflows/build.yml/badge.svg)](https://github.com/notmazidzomader/torrent-checker/actions/workflows/build.yml)
[![Platform: Windows 10 and 11](https://img.shields.io/badge/platform-Windows%2010%20%7C%2011-0078D6?logo=windows&logoColor=white)](#download)
[![Made with Go](https://img.shields.io/badge/Go-1.22%2B-00ADD8?logo=go&logoColor=white)](https://go.dev/)
[![License: MIT](https://img.shields.io/badge/license-MIT-17895B)](LICENSE)

[Download](#download) &nbsp;&bull;&nbsp; [Using it](#using-it) &nbsp;&bull;&nbsp; [How it works](#how-it-works) &nbsp;&bull;&nbsp; [Build from source](#build-from-source)

<br>

<img src="docs/images/checking.gif" width="900" alt="Torrent Checker testing eight torrents: piece maps fill in as peers answer, and each row gets a verdict">

</div>

---

## Why

Seeder counts lie. Trackers keep listing peers that left months ago, so a torrent that shows "37 seeders" can sit in your client at 0% for weeks, reserving disk space and never finishing.

Torrent Checker doesn't take the trackers' word for it. It finds the real peers, connects to them, and asks which pieces of the file each one has. If the complete file exists somewhere right now, you'll know. If only 62% of it exists anywhere, you'll know that too, before you waste the space.

## Features

- **A real answer, not a guess.** Every torrent is checked against its trackers, the DHT network and live peers, then gets a plain verdict: Alive, Probably OK, Risky, Stuck or Dead.
- **Piece map.** A bar per torrent shows which parts of the file exist in the swarm. Gaps in red are parts nobody has.
- **Single or batch.** Drop in one .torrent file, a whole folder of them, magnet links, bare info hashes, or a .txt file full of magnets.
- **Patient checking.** Busy peers get a second and third try, and the trackers are asked again for fresh peers. You choose how long to spend on each torrent (about 1, 2 or 4 minutes).
- **Add to your torrent app.** Tick the torrents you want and send them to qBittorrent, µTorrent, BitTorrent, Deluge, Tixati or whatever app Windows uses for torrents. Magnet links arrive as ready-made .torrent files, so they start straight away.
- **Safe for private trackers.** Private torrents are only checked on their own tracker. No DHT, no public trackers, no peer connections, so your account stays clean.
- **Nothing gets downloaded** except the small file list of magnet links.
- **CSV export** of every result, for spreadsheets or record-keeping.
- **One small exe.** No installer, no runtime, no account. Follows Windows light and dark mode.

## Download

1. Go to [**Releases**](https://github.com/notmazidzomader/torrent-checker/releases/latest) and download `TorrentChecker.exe`.
2. Double-click it. That's it.

> [!NOTE]
> The app isn't code-signed, so Windows may show **"Windows protected your PC"** the first time. Click **More info**, then **Run anyway**.

**Requirements:** Windows 10 or 11 (64-bit). The window uses Microsoft Edge WebView2, which is built into Windows 11 and up-to-date Windows 10. If it's missing, Torrent Checker opens in your web browser instead.

## Using it

<img src="docs/images/start.png" width="900" alt="The start screen: a drop zone for torrent files and folders, a box for magnet links, and a key to the verdicts">

### Add torrents

- Drag .torrent files, folders or .txt files of magnet links anywhere into the window.
- Or click **Add files** / **Add folder**.
- Or paste magnet links and info hashes into the box (or press <kbd>Ctrl</kbd>+<kbd>V</kbd> anywhere in the window).
- You can also drop files straight onto `TorrentChecker.exe`.

Checking starts by itself, 4 torrents at a time. Torrents that are clearly alive finish in seconds; the rest get as long as your time setting allows.

### Read the results

<img src="docs/images/results.png" width="900" alt="Results for eight torrents with verdicts, piece maps, seeders, leechers and sizes">

| Verdict | What it means |
| --- | --- |
| 🟢 **Alive** | The complete file exists right now: at least one peer has all of it, or every piece exists among the peers. It will download. |
| 🟢 **Probably OK** | Trackers list seeders, but none could be reached to confirm (often a firewall on their side or yours). |
| 🟡 **Risky** | People are sharing it, but nobody reachable has all of it. It may never finish. |
| 🟠 **Stuck** | Part of the file doesn't exist anywhere. The download will stall at the percentage shown. |
| 🔴 **Dead** | No seeders and no peers anywhere. It will sit in your client forever. |
| ⚪ **Unknown** | Nothing answered. Usually your internet connection, firewall or VPN. |

Use the tabs to show one kind at a time, then **Remove N shown** or **Export CSV**. **Reset list** clears everything and starts over. Your .torrent files are never deleted or changed.

### See the details

Click any row to see what every tracker said, how many peers answered, whether the file list came from peers, and buttons to copy the magnet link or info hash.

<img src="docs/images/dark-details.png" width="900" alt="An expanded row in dark mode showing tracker answers, the peer test result and the info hash">

### Add torrents to your torrent app

Tick the boxes on the left (<kbd>Shift</kbd>-click selects a range, <kbd>Ctrl</kbd>+<kbd>A</kbd> selects everything shown) or click **Select N alive**, then click **Add to torrent app**. If your selection includes torrents that won't finish, you're asked first.

<img src="docs/images/add-to-app.png" width="900" alt="Five torrents selected, with a prompt offering to add only the four that will finish">

Torrents you've sent are tagged **In your app**. Torrent Checker hands each one to whichever app Windows opens .torrent files and magnet links with, so it works with any client and needs no setup.

### Settings

<img src="docs/images/settings.png" width="420" alt="The settings dialog: time per torrent, DHT search, public trackers and how many torrents to check at once">

| Time per torrent | Up to | Good for |
| --- | --- | --- |
| Normal | about 1 minute | Big lists where you want a fast first pass |
| **Thorough** (default) | about 2 minutes | Most people |
| Maximum | about 4 minutes | Rare or old torrents with slow, busy peers |

**Quick check** (top right) only asks the trackers. It's much faster but can't confirm that the file really exists. Settings are remembered between runs.

### Keyboard shortcuts

| Keys | Action |
| --- | --- |
| <kbd>Ctrl</kbd>+<kbd>O</kbd> | Add files |
| <kbd>Ctrl</kbd>+<kbd>V</kbd> | Add the magnet links on the clipboard |
| <kbd>Ctrl</kbd>+<kbd>F</kbd> | Find by name or hash |
| <kbd>Ctrl</kbd>+<kbd>A</kbd> | Select all shown |
| <kbd>Esc</kbd> | Clear the selection |
| <kbd>Ctrl</kbd>+<kbd>Enter</kbd> | Add the links typed in the box |

## How it works

```mermaid
flowchart LR
    A[".torrent / magnet / hash"] --> B["Trackers<br/>seeders, leechers, peer list"]
    A --> C["DHT network<br/>more peers"]
    B --> D["Peer test<br/>connect and ask which pieces each peer has"]
    C --> D
    D -->|"not sure yet"| E["Wait, ask trackers again,<br/>retry silent peers"]
    E --> D
    D --> F["Verdict + piece map"]
```

1. **Trackers.** Every tracker in the torrent, plus a few large public ones, is asked for seeder and leecher counts (scrape) and a list of peers (announce). Both UDP ([BEP 15](https://www.bittorrent.org/beps/bep_0015.html)) and HTTP trackers are supported.
2. **DHT.** The Mainline DHT ([BEP 5](https://www.bittorrent.org/beps/bep_0005.html)) is searched for peers the trackers don't know about. This is how magnet links without trackers get checked.
3. **Peer test.** Peers get a standard BitTorrent handshake (up to 120 per round, 30 at once) ([BEP 3](https://www.bittorrent.org/beps/bep_0003.html)). Each peer reports which pieces it has (bitfield, or `have all` / `have none` from [BEP 6](https://www.bittorrent.org/beps/bep_0006.html)). For magnet links, the file list is fetched from peers ([BEP 9](https://www.bittorrent.org/beps/bep_0009.html) and [BEP 10](https://www.bittorrent.org/beps/bep_0010.html)) and verified against the info hash. No file data is ever requested.
4. **More rounds.** If the answer still isn't clear, it waits a moment, asks the trackers and DHT again for fresh peers, and retries peers that didn't answer (up to three tries each), until the time per torrent runs out.
5. **Verdict.** The answers are combined into one piece map: a torrent is Alive when a peer has every piece, or every piece exists somewhere among the peers.

## Privacy and safety

- **Private torrents** (marked private in the .torrent file) are only scraped on their own tracker. Torrent Checker never announces your passkey, never uses the DHT or public trackers for them, and never connects to their peers.
- **Nothing is downloaded** except the info dictionary (file list) of magnet links, which is a few kilobytes.
- **No telemetry, no accounts.** The window talks to the checker over `127.0.0.1` only, protected by a random token for each run.
- **Files it keeps:**

  | What | Where |
  | --- | --- |
  | Settings | `%APPDATA%\TorrentChecker\settings.json` |
  | .torrent copies handed to your torrent app (removed after 7 days) | `%LOCALAPPDATA%\TorrentChecker\Sent` |
  | Window engine data | `%LOCALAPPDATA%\TorrentChecker\WebView2` |

## Troubleshooting

<details>
<summary><b>Everything comes back Unknown</b></summary>

Nothing could reach the trackers or the DHT. Check your internet connection. Some VPNs, school or office networks and ISPs block BitTorrent traffic; try another network. If the Windows Firewall asked about network access, either answer works for checking.
</details>

<details>
<summary><b>A torrent I know is fine shows Probably OK instead of Alive</b></summary>

The trackers report seeders, but none of them accepted a connection from your network. Their seeders may be behind firewalls, or yours may be blocking outgoing connections. Your torrent app may still download it, because peers can also connect to you. Try **Maximum** time in Settings for rare torrents.
</details>

<details>
<summary><b>"Add to torrent app" says no app is set up</b></summary>

Windows doesn't know which app opens .torrent files and magnet links. Open **Settings > Apps > Default apps**, find your torrent app and set it as the default for `.torrent` and `MAGNET`.
</details>

<details>
<summary><b>My torrent app asks where to save every torrent</b></summary>

That's the app's own setting. In qBittorrent: **Options > Downloads > Show dialog when adding torrents**.
</details>

<details>
<summary><b>Can I change the public trackers it asks?</b></summary>

Yes. Put a `trackers.txt` next to `TorrentChecker.exe` with one tracker URL per line. It replaces the built-in list.
</details>

## Limitations

- A result is a snapshot. A swarm that's alive now can die tomorrow, and seeders can come back.
- Peers that only accept encrypted connections don't answer the plain handshake, so they aren't counted.
- The DHT search uses IPv4. IPv6 peers from trackers are tested.
- For BitTorrent v2-only torrents the piece map isn't drawn; full seeds are still detected.

## Build from source

You need [Go 1.22 or newer](https://go.dev/dl/). On Windows:

```bat
git clone https://github.com/notmazidzomader/torrent-checker.git
cd torrent-checker
build.bat
```

or, from any OS (cross-compiling works without any C toolchain):

```sh
GOOS=windows GOARCH=amd64 go build -trimpath -ldflags "-s -w -H windowsgui" -o TorrentChecker.exe .
```

Run the tests, which spin up fake trackers, a fake DHT node and fake peers on your own machine:

```sh
go test ./...
```

To try the interface in a browser against a simulated swarm (this is how the screenshots above were made):

```sh
DEMO_DIR=/tmp/demo go test -run TestDemo -timeout 30m .
# then open the address written to /tmp/demo/url.txt
```

Pushing a tag such as `v1.0.0` makes the GitHub Actions workflow build the exe and attach it to a release.

### Project layout

| Path | What's inside |
| --- | --- |
| `main.go`, `window_windows.go` | Starts the app and opens the WebView2 window |
| `app.go`, `server.go` | The list, the check queue and the local API the window talks to |
| `ui/index.html` | The whole interface (HTML, CSS and JavaScript, embedded in the exe) |
| `check.go` | Runs one check and decides the verdict |
| `tracker.go`, `dht.go`, `peer.go` | UDP/HTTP trackers, DHT search and the peer test |
| `torrent.go`, `bencode.go` | Reading .torrent files and magnet links |
| `client.go` | Handing torrents to your torrent app |
| `swarm_test.go`, `demo_test.go` | Tests and the simulated swarm |
| `rsrc_windows_amd64.syso` | Icon, version info and DPI-aware manifest, rebuilt with `tools/genres` |

## Contributing

[Bug reports](https://github.com/notmazidzomader/torrent-checker/issues) and pull requests are welcome. Please run `go vet ./...` and `go test ./...` before sending a change, and include the torrent's info hash (not the file) if a verdict looks wrong.

## License

[MIT](LICENSE) © 2026 [Mazid](https://github.com/notmazidzomader)

---

<sub>Torrent Checker is a tool for checking torrents you have the right to download, such as Linux distributions, open-licensed media and your own files. It doesn't host, index or download any content.</sub>
