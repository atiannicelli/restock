# Manual spikes for the root-only risks

`docs/architecture.md` lists the risks to validate in the MVP spike. Three of them need a LaunchDaemon, the `_restock`
service user or a privileged port. Automated tests can't cover them without changing a Mac's system settings, so this
page gives a manual procedure for each. Run them on a spare Mac, or a macOS 26 VM, that you can reset afterwards.

Each procedure ends with a clean-up step. Record the macOS version, the Mac model and the result in the pull request
that closes the spike.

## Before you start

1. Build the daemon: `cd restockd && make build`.
2. Install Ollama's CLI (`brew install ollama`) or unpack the release that the catalog's `runtime-ollama` item pins.
3. Create a throwaway service user. Restock's helper normally does this; for the spike, do it by hand:

   ```sh
   sudo dscl . -create /Users/_restock_spike
   sudo dscl . -create /Users/_restock_spike UniqueID 498
   sudo dscl . -create /Users/_restock_spike PrimaryGroupID 20
   sudo dscl . -create /Users/_restock_spike UserShell /usr/bin/false
   sudo dscl . -create /Users/_restock_spike NFSHomeDirectory /var/empty
   sudo dscl . -create /Users/_restock_spike IsHidden 1
   sudo mkdir -p /Users/Shared/RestockSpike && sudo chown _restock_spike /Users/Shared/RestockSpike
   ```

Check that UID 498 is free first (`dscl . -list /Users UniqueID | sort -nk2`).

## 1. Metal access for Ollama started by a pre-login LaunchDaemon

**Risk.** `ollama serve` started by a LaunchDaemon, as a user with no login session, may not get a Metal device. It
would then run on the CPU, which is 5–20 times slower.

**Procedure**

1. Pull a small model as the spike user, so the daemon has something to load:

   ```sh
   sudo -u _restock_spike env OLLAMA_MODELS=/Users/Shared/RestockSpike/models HOME=/var/empty \
     ollama serve &   # in one terminal
   OLLAMA_HOST=127.0.0.1:11434 ollama pull qwen3:0.6b
   kill %1
   ```

2. Write `/Library/LaunchDaemons/io.github.atiannicelli.restock.spike-ollama.plist`:

   ```xml
   <?xml version="1.0" encoding="UTF-8"?>
   <!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
   <plist version="1.0"><dict>
     <key>Label</key><string>io.github.atiannicelli.restock.spike-ollama</string>
     <key>UserName</key><string>_restock_spike</string>
     <key>ProgramArguments</key><array>
       <string>/opt/homebrew/bin/ollama</string><string>serve</string>
     </array>
     <key>EnvironmentVariables</key><dict>
       <key>OLLAMA_HOST</key><string>127.0.0.1:8702</string>
       <key>OLLAMA_MODELS</key><string>/Users/Shared/RestockSpike/models</string>
       <key>HOME</key><string>/var/empty</string>
     </dict>
     <key>RunAtLoad</key><true/>
     <key>KeepAlive</key><true/>
     <key>StandardErrorPath</key><string>/Users/Shared/RestockSpike/ollama.log</string>
   </dict></plist>
   ```

3. `sudo launchctl bootstrap system /Library/LaunchDaemons/io.github.atiannicelli.restock.spike-ollama.plist`.
4. Restart the Mac and **don't log in**. From another machine, `ssh` in (turn on Remote Login first) and run:

   ```sh
   curl -s http://127.0.0.1:8702/api/generate -d '{"model":"qwen3:0.6b","prompt":"hi","stream":false}' | head -c 300
   curl -s http://127.0.0.1:8702/api/ps
   grep -iE 'metal|gpu|offload' /Users/Shared/RestockSpike/ollama.log | tail
   ```

**Pass.** `/api/ps` reports `size_vram` equal to the model's `size`, and the log shows the layers offloaded to Metal.
Note the tokens per second from the generate response (`eval_count / eval_duration`) and compare it with the same
request after logging in.

**If it fails.** Use the fallback the architecture names: run `ollama` as a LaunchAgent for a dedicated auto-login
account. `restockd` already treats Ollama as a supervised service at a fixed loopback address, so only the
packaging changes. `GET /v1/ai` reports `ollama.gpu: false` when Ollama runs on the CPU.

**Clean up.** `sudo launchctl bootout system/io.github.atiannicelli.restock.spike-ollama`, then delete the plist.

## 2. Binding port 80 as `_restock`

**Risk.** Since macOS 10.14, unprivileged processes can bind ports below 1024 on the wildcard address. The gateway
binds `127.0.0.1:80` all the time, and `0.0.0.0:80` while LAN sharing is on. Both must work for a non-root user.

**Procedure**

1. Check that nothing else uses port 80: `sudo lsof -nP -iTCP:80 -sTCP:LISTEN`.
2. Run the daemon as the spike user in dev mode, but with the production ports:

   ```sh
   sudo -u _restock_spike ./bin/restockd --dev --state-dir /Users/Shared/RestockSpike/state \
     --stockpile /Users/Shared/RestockSpike/stock --local-catalog ../catalog --gateway-port 80
   ```

3. Check the loopback listener: `curl -sI http://127.0.0.1/` returns `200`.
4. Turn on sharing through the admin socket. In dev mode the socket is under the state directory:

   ```sh
   sudo curl -s --unix-socket /Users/Shared/RestockSpike/state/run/admin.sock \
     -X PUT http://localhost/v1/lan/sharing -H 'content-type: application/json' -d '{"enabled":true}'
   ```

5. From another device on the LAN, `curl -sI http://<mac-ip>/` returns `200`. The macOS firewall may prompt once.
6. Turn sharing off again and check the LAN request fails while the loopback one still works.

**Pass.** Both listeners bind on port 80, and `GET /v1/system` reports `gateway.port: 80`.

**If it fails.** `restockd` already falls back to 8080 (`--gateway-fallback-port`) and reports the port it got. The remaining
fallback is launchd socket activation: the plist declares `Sockets` for port 80, launchd binds them as root, and
`restockd` takes them with `launch_activate_socket`. That needs a small cgo shim and is not built yet.

**Clean up.** Stop the daemon and delete `/Users/Shared/RestockSpike/state`.

## 3. `restock.local` from a daemon

**Risk.** Registering an extra host name with mDNSResponder (`DNSServiceRegisterRecord`) from a process with no login
session may fail, and a second Mac running Restock on the same network will collide on `restock.local`.

**Procedure**

1. With the daemon from spike 2 running and sharing on, from another Mac run `dns-sd -G v4 restock.local` and
   `dns-sd -B _http._tcp`. The first should resolve to this Mac, and the second should list "Restock on <name>".
2. From an iPhone on the same network, open `http://restock.local/`.
3. Start a second Restock (another Mac or VM) on the same network, turn sharing on there too, and repeat step 1. One
   of them should fall back to `restock-2.local`, and both Macs' `GET /v1/lan` should report the name they actually own.
4. Turn sharing off and check that `dns-sd -G v4 restock.local` stops resolving within a minute.

**Pass.** The name resolves while sharing is on, without a logged-in user, and conflicts are resolved by renaming.

**Clean up.** Stop the daemons.

## Final clean-up

```sh
sudo dscl . -delete /Users/_restock_spike
sudo rm -rf /Users/Shared/RestockSpike
```
