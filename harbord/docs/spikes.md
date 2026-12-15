# Manual spikes for the root-only risks

`docs/architecture.md` lists the risks to validate in the MVP spike. Three of them need a LaunchDaemon, the `_harbor`
service user or a privileged port. Automated tests can't cover them without changing a Mac's system settings, so this
page gives a manual procedure for each. Run them on a spare Mac, or a macOS 26 VM, that you can reset afterwards.

Each procedure ends with a clean-up step. Record the macOS version, the Mac model and the result in the pull request
that closes the spike.

## Before you start

1. Build the daemon: `cd harbord && make build`.
2. Install Ollama's CLI (`brew install ollama`) or unpack the release that the catalog's `runtime-ollama` item pins.
3. Create a throwaway service user. Snug Harbor's helper normally does this; for the spike, do it by hand:

   ```sh
   sudo dscl . -create /Users/_harbor_spike
   sudo dscl . -create /Users/_harbor_spike UniqueID 498
   sudo dscl . -create /Users/_harbor_spike PrimaryGroupID 20
   sudo dscl . -create /Users/_harbor_spike UserShell /usr/bin/false
   sudo dscl . -create /Users/_harbor_spike NFSHomeDirectory /var/empty
   sudo dscl . -create /Users/_harbor_spike IsHidden 1
   sudo mkdir -p /Users/Shared/SnugHarborSpike && sudo chown _harbor_spike /Users/Shared/SnugHarborSpike
   ```

Check that UID 498 is free first (`dscl . -list /Users UniqueID | sort -nk2`).

## 1. Metal access for Ollama started by a pre-login LaunchDaemon

**Risk.** `ollama serve` started by a LaunchDaemon, as a user with no login session, may not get a Metal device. It
would then run on the CPU, which is 5–20 times slower.

**Procedure**

1. Pull a small model as the spike user, so the daemon has something to load:

   ```sh
   sudo -u _harbor_spike env OLLAMA_MODELS=/Users/Shared/SnugHarborSpike/models HOME=/var/empty \
     ollama serve &   # in one terminal
   OLLAMA_HOST=127.0.0.1:11434 ollama pull qwen3:0.6b
   kill %1
   ```

2. Write `/Library/LaunchDaemons/io.github.atiannicelli.snug-harbor.spike-ollama.plist`:

   ```xml
   <?xml version="1.0" encoding="UTF-8"?>
   <!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
   <plist version="1.0"><dict>
     <key>Label</key><string>io.github.atiannicelli.snug-harbor.spike-ollama</string>
     <key>UserName</key><string>_harbor_spike</string>
     <key>ProgramArguments</key><array>
       <string>/opt/homebrew/bin/ollama</string><string>serve</string>
     </array>
     <key>EnvironmentVariables</key><dict>
       <key>OLLAMA_HOST</key><string>127.0.0.1:8702</string>
       <key>OLLAMA_MODELS</key><string>/Users/Shared/SnugHarborSpike/models</string>
       <key>HOME</key><string>/var/empty</string>
     </dict>
     <key>RunAtLoad</key><true/>
     <key>KeepAlive</key><true/>
     <key>StandardErrorPath</key><string>/Users/Shared/SnugHarborSpike/ollama.log</string>
   </dict></plist>
   ```

3. `sudo launchctl bootstrap system /Library/LaunchDaemons/io.github.atiannicelli.snug-harbor.spike-ollama.plist`.
4. Restart the Mac and **don't log in**. From another machine, `ssh` in (turn on Remote Login first) and run:

   ```sh
   curl -s http://127.0.0.1:8702/api/generate -d '{"model":"qwen3:0.6b","prompt":"hi","stream":false}' | head -c 300
   curl -s http://127.0.0.1:8702/api/ps
   grep -iE 'metal|gpu|offload' /Users/Shared/SnugHarborSpike/ollama.log | tail
   ```

**Pass.** `/api/ps` reports `size_vram` equal to the model's `size`, and the log shows the layers offloaded to Metal.
Note the tokens per second from the generate response (`eval_count / eval_duration`) and compare it with the same
request after logging in.

**If it fails.** Use the fallback the architecture names: run `ollama` as a LaunchAgent for a dedicated auto-login
account. `harbord` already treats Ollama as a supervised service at a fixed loopback address, so only the
packaging changes. `GET /v1/ai` reports `ollama.gpu: false` when Ollama runs on the CPU.

**Clean up.** `sudo launchctl bootout system/io.github.atiannicelli.snug-harbor.spike-ollama`, then delete the plist.

## 2. Binding port 80 as `_harbor`

**Risk.** Since macOS 10.14, unprivileged processes can bind ports below 1024 on the wildcard address. The gateway
binds `127.0.0.1:80` all the time, and `0.0.0.0:80` while LAN sharing is on. Both must work for a non-root user.

**Procedure**

1. Check that nothing else uses port 80: `sudo lsof -nP -iTCP:80 -sTCP:LISTEN`.
2. Run the daemon as the spike user in dev mode, but with the production ports:

   ```sh
   sudo -u _harbor_spike ./bin/harbord --dev --state-dir /Users/Shared/SnugHarborSpike/state \
     --stockpile /Users/Shared/SnugHarborSpike/stock --local-catalog ../catalog --gateway-port 80
   ```

3. Check the loopback listener: `curl -sI http://127.0.0.1/` returns `200`.
4. Turn on sharing through the admin socket. In dev mode the socket is under the state directory:

   ```sh
   sudo curl -s --unix-socket /Users/Shared/SnugHarborSpike/state/run/admin.sock \
     -X PUT http://localhost/v1/lan/sharing -H 'content-type: application/json' -d '{"enabled":true}'
   ```

5. From another device on the LAN, `curl -sI http://<mac-ip>/` returns `200`. The macOS firewall may prompt once.
6. Turn sharing off again and check the LAN request fails while the loopback one still works.

**Pass.** Both listeners bind on port 80, and `GET /v1/system` reports `gateway.port: 80`.

**If it fails.** `harbord` already falls back to 8080 (`--gateway-fallback-port`) and reports the port it got. The remaining
fallback is launchd socket activation: the plist declares `Sockets` for port 80, launchd binds them as root, and
`harbord` takes them with `launch_activate_socket`. That needs a small cgo shim and is not built yet.

**Clean up.** Stop the daemon and delete `/Users/Shared/SnugHarborSpike/state`.

## 3. `harbor.local` from a daemon

**Risk.** Registering an extra host name with mDNSResponder (`DNSServiceRegisterRecord`) from a process with no login
session may fail, and a second Mac running Snug Harbor on the same network will collide on `harbor.local`.

**Procedure**

1. With the daemon from spike 2 running and sharing on, from another Mac run `dns-sd -G v4 harbor.local` and
   `dns-sd -B _http._tcp`. The first should resolve to this Mac, and the second should list "Snug Harbor on <name>".
2. From an iPhone on the same network, open `http://harbor.local/`.
3. Start a second Snug Harbor (another Mac or VM) on the same network, turn sharing on there too, and repeat step 1. One
   of them should fall back to `harbor-2.local`, and both Macs' `GET /v1/lan` should report the name they actually own.
4. Turn sharing off and check that `dns-sd -G v4 harbor.local` stops resolving within a minute.

**Pass.** The name resolves while sharing is on, without a logged-in user, and conflicts are resolved by renaming.

**Clean up.** Stop the daemons.

## 4. Immich on Apple `container` before login

**Background.** A spike ran Immich v3.4.2's official images on Apple's `container` 1.7.1, on macOS 26.7.2 (arm64,
FileVault on). Findings:

- **Starting without a login.** The runtime registers its services in the caller's per-user launchd domain, so a
  system daemon can't drive it directly. A LaunchAgent in the Background session of a role account's `user/<uid>`
  domain, bootstrapped by a system daemon running as that account, started the runtime and the four containers in
  26 s without root and with nobody logged in to that account. This is the pattern `harbord`'s containers agent uses.
  The runtime ignores `CONTAINER_APP_ROOT` from a plist, so the agent passes `--app-root`, and `--enable-kernel-install`
  or `--disable-kernel-install`, to `container system start`.
- **The fallback**, a LaunchAgent in the admin's `gui/<uid>` session, also worked, but Snug Harbor doesn't use it. A
  second agent running as the admin would fight `harbord`'s over the runtime and own files `_harbor` needs. Instead,
  if the runtime won't start before login, the agent retries until someone logs in and the readiness checklist
  suggests automatic login.
- **Storage.** Postgres runs on a container volume, which Immich recommends over shared filesystems, and the library
  in a folder shared from the Mac. A volume attaches to only one running container.
- **Memory.** About 5.2 GB under load with the limits in `services/immich/stack.go`; `harbord` reserves 6.3 GB.
- **Networking.** Only the server is published, on `127.0.0.1:8706`. The Mac itself can reach Postgres and Valkey on
  the runtime's network, so both have random passwords.
- **Offline.** Saving all four images, the runtime's init image and the guest kernel was enough to recreate
  everything with the network off. The machine-learning models are stocked into Immich's model cache.
- **Risks.** The runtime is young and has no restart policy, so the agent is the watchdog. Only one runtime can run
  per Mac. The runtime's per-user helpers linger after it stops until the next reboot. GHCR rate-limits large image
  downloads, so stocking retries.

The one thing not yet proven is a cold boot with nobody logged in. Run it on the Mac that will serve Photos.

**Procedure.**

1. Check the Mac is set up as [server-setup.md](../../docs/server-setup.md) says: FileVault off, automatic login off,
   Remote Login on, and restart after power failure on (`pmset -g | grep autorestart` shows `1`).
2. In the Snug Harbor app, add Immich in Settings › Photos, install the container runtime, and wait until Settings › Photos
   shows Immich running. Note the Mac's LAN address.
3. Log out of the desktop (Apple menu > Log Out), then over SSH run `sudo shutdown -r now`. For a stronger test, pull
   the power instead.
4. After about three minutes, without logging in at the screen, SSH in and run:

   ```sh
   curl -s http://localhost:2283/api/server/ping
   stat -f %Su /dev/console
   launchctl print user/$(id -u _harbor)/io.github.atiannicelli.snug-harbor.containers | grep -E 'state|session'
   tail -n 20 /Library/Logs/SnugHarbor/immich.log
   ```

5. From a phone on the Wi-Fi, open `http://<mac-ip>:2283`.

**Pass.** The ping returns `{"res":"pong"}`, the console user is `root` (the login window), the agent is running in the
`Background` session, and the log shows the stack came up before your SSH login (`last -1`). If the log shows
`waiting_for_login` instead, Photos needs automatic login on this Mac; keep `immich.log` and the output of
`log show --last boot --predicate 'process == "launchd"' | grep -i restock` in the pull request.

**Clean up.** Nothing; Snug Harbor keeps running.

## Final clean-up

```sh
sudo dscl . -delete /Users/_harbor_spike
sudo rm -rf /Users/Shared/SnugHarborSpike
```
