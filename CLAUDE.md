# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Status

Spec in `docs/README.md`, task specs in `tasks/TASK-0*.md` (all four done; untested on real Windows hardware yet). Install/auto-start docs: `docs/INSTALL.md`. Read the relevant task file before implementing a component — each one names its target file paths and checklist.

## What this is

A Windows 11 PoC in Go: detects an active Microsoft Teams call by inspecting WASAPI capture sessions on the default microphone, then shows tray/toast feedback and drives an ESP32-S3 LED ring. Single binary, tray mode by default, `--headless` for no UI. Deliberately **no Windows Service**: Session 0 has no tray/toast and may not see Teams' mic session; auto-start is via the `HKCU\...\Run` registry key instead.

## Architecture (pipeline)

1. **Detector** (`pkg/detector/wca_detector.go`, TASK-01) — `go-wca`: init COM on the worker goroutine → `GetDefaultAudioEndpoint(eCapture, eCommunications)` → `IAudioSessionManager2` → enumerate sessions → `IAudioSessionControl2.GetProcessId()` → resolve exe name via `QueryFullProcessImageNameW` (`golang.org/x/sys/windows`). Call is active if any of `ms-teams.exe`, `Teams.exe`, `msteams.exe` has state `AudioSessionStateActive` (1). Exposes `IsTeamsCallActive() (bool, error)`.
2. **Event manager** (`pkg/events/event_manager.go`, TASK-02) — polls the detector (default 1000ms), debounces (default 2 consecutive matching reads; mic flickers, so IN_CALL→IDLE must be stabilized), emits `StateIdle`/`StateInCall` transitions via `OnStateChange(func(CallState))` callbacks. Takes a `Check func() (bool, error)` so it has no Windows dependency; `Run` calls Check on its own goroutine, so the caller must `detector.InitCOM()` on that goroutine first.
3. **Consumers** of state changes, independent of each other:
   - **UI** (`cmd/app/main.go`, `pkg/ui/tray.go`, `pkg/ui/toast.go`, TASK-03) — `getlantern/systray` menu (status, auto-start toggle, exit), toast on call start/end, `--headless` flag, auto-start via `HKCU\...\Run`.
   - **Actuator** (`pkg/actuator/`, TASK-04) — `Actuator` interface `SetCallState(active bool) error`; `SerialActuator` (`go.bug.st/serial`, e.g. `COM3`, auto-reconnect) and `HTTPActuator` (e.g. `http://192.168.1.50/led`). Payload is the line `CALL_ON` / `CALL_OFF` (newline-terminated). HTTP sends it as a `text/plain` POST body. Serial opens the port lazily and on a write error closes, reopens and retries once.

## Build notes

- Target is Windows only (COM/WASAPI, systray, svc). Development machine is macOS, so cross-compile: `GOOS=windows GOARCH=amd64 go build ./cmd/app`. The detector can't run or be integration-tested on macOS; keep platform-agnostic logic (debounce/state machine, actuator payloads) testable with plain `go test ./pkg/events/... ./pkg/actuator/...`.
- Go 1.21+ (module `teams_monitor`).
- Windows-only code uses `//go:build windows` or `_windows` filenames; keep pure logic in untagged files so it tests on macOS (e.g. `pkg/detector/teams.go`).
- Commands:
  - `go test ./...` — macOS-runnable tests
  - `GOOS=windows GOARCH=amd64 go build -ldflags -H=windowsgui -o teams_monitor.exe ./cmd/app` — release build (no console window; logs in `logs\teams_monitor-YYYY-MM-DD.log` next to the exe, one file per day via `pkg/dailylog`; tray "View logs" opens the folder, never a file, since logs can be big)
  - `go test -run TestIsTeamsProcess ./pkg/detector` — single test
  - `GOOS=windows go vet ./...` — type-check Windows code from macOS
  - On Windows: `go test -v -run TestIsTeamsCallActive ./pkg/detector` — live mic-session check (logs result)
- go-wca gotcha: `GetProcessId` returns an error for multi-process sessions (`AUDCLNT_S_NO_SINGLE_PROCESS` is a success HRESULT but go-wca treats non-zero as error); the detector skips such sessions.
- `cmd/app` starts the manager goroutine (which owns COM) before the tray; the tray registers its listener in `onReady` and syncs to `mgr.State()`. A named mutex (`Local\TeamsMonitor`) enforces a single instance, because the HKCU Run key and the scheduled task (`deploy/install-task.ps1`) can both launch it.
- Config: `teams_monitor.xml` next to the exe (`pkg/config`, example `teams_monitor.example.xml`, gitignored) sets flag defaults: processes → `detector.TeamsExes`, `actuator mode` serial/http/both → `--serial`/`--http` (`http://<wifi ip>/led`), `fx`. `deploy/flash.ps1` reads the same file to write `secrets.h` (incl. optional static IP `WIFI_IP`/`WIFI_GATEWAY`/`WIFI_SUBNET`) and flashes, stopping/restarting the app around the upload.
- Teammate ping page: `pkg/web` (embedded `index.html` + `welcome.html`, `POST /ping?nick=` (nick required, `^[A-Za-z0-9]{2,16}$`, same rule in both pages; 400 `Nick no válido` sends the page to `GET /welcome`, which stores it in `localStorage.nick` with `nick_until` (next midnight in `<web timezone>`/`--web-tz`, default America/Bogota, from `GET /config`; `cmd/app` imports `time/tzdata` since Windows lacks zoneinfo); `index.html` redirects there first if it's missing or expired; expiry is page-side only), `GET /status` (caller's real queue place: `{position, ahead, playing, queue}`, `queue` = nicks with the playing one first, shown cut to 8 chars + `…`, polled by the page), cooldown still keyed by client IP, not nick, `GET /ranking` = top 10 `{nick, pings}` accepted pings since app start (in memory only, case-insensitive, max 200 nicks), per-client cooldown + bounded queue, client = last `X-Forwarded-For` entry only when from loopback). `--web 127.0.0.1:8080`, published via `tailscale funnel --bg 8080` (docs/INSTALL.md §5). Page title is "The Teams-Ring"; the owner's name is deliberately not shown ("El aro de <name>" read badly), so there's no name setting. Effects: firmware `FX_NAMES` = `web.Effects` (11, by FX number; `TestEffectsMatchFirmware` checks it and that index.html has a label + look per name). `GET /config` gives the page `{duration, fx, pickfx, effects, nick_until}`; `POST /ping?fx=n` picks the effect (ignored unless pickfx). `web.New(start, stop, opts)`: `start(fx, nick)` sends `FX <n>` and (unless headless) toasts `Ping de <nick>` (error if no actuator took it, via `Group.Send`), the worker sleeps `--web-duration` (1-60s, checked in main), then stop restores `mgr.State()`. If start fails the ping stays at the queue head and is retried every 5s (`ring_offline` in `/status`); pings waiting 15 min are dropped.
- Resync: the board only gets transitions, so `--resync` (30s) resends the state via `actuator.Group.Sync` (one command at a time; errors logged only on change), skipped while a teammate ping plays. Firmware: repeated identical `FX n` doesn't restart the effect; when dark it repaints black every 1s; boot line and `GET /` report `ESP.getResetReason()` (`GET /` also `WiFi.RSSI()`); WiFi modem sleep is off (`WIFI_NONE_SLEEP`) so requests aren't delayed or dropped; with WiFi, 5 min without any HTTP request → `ESP.restart()` (network watchdog: the board once stayed powered but off the network until RST).
- `ui.RunTray` waits for the `Shell_TrayWnd` window before `systray.Run`: at logon the app can beat Explorer, and getlantern/systray then silently never shows the icon or menu.
- Tray icons are `pkg/ui/icons/{idle,call}.ico` (multi-size, PNG-embedded), loaded with `go:embed`.
- Firmware: `firmware/esp8266` (PlatformIO, Arduino core, Adafruit NeoPixel), 12× WS2812 on D4. The actual board is an ESP8266, not the ESP32-S3 the spec names. Build with `cd firmware/esp8266 && pio run`; flash with `pio run -t upload`. WiFi/HTTP compiles in only if the gitignored `src/secrets.h` exists (`__has_include`); otherwise it's serial-only.
