# Setting up a Restock server

Restock works best on a dedicated Mac that stays on, restarts on its own after a power cut and serves the stockpile
before anyone logs in. This guide covers the hardware, the macOS settings and the drills that make that work.
Restock's onboarding wizard runs a **server-readiness checklist** that checks each of these settings and can apply most
of them for you. The commands below are what it runs, for anyone who wants to do it by hand or check its work.

- [Hardware](#hardware)
- [Before installing](#before-installing)
- [Install Restock](#install-restock)
- [Unattended recovery checklist](#unattended-recovery-checklist)
- [Stockpile drives](#stockpile-drives)
- [Network](#network)
- [The offline drill](#the-offline-drill)
- [Maintenance](#maintenance)
- [Troubleshooting](#troubleshooting)

## Hardware

| Part | Recommendation |
|---|---|
| **Mac** | Any Apple-silicon Mac running macOS 26 or later. A Mac mini is ideal: small, quiet, about 5–10 W at idle, and it can restart on its own after a power cut. A laptop works but can't restart on its own after a power failure. |
| **Memory** | 16 GB runs the library, maps and a small AI model (Qwen3 4B). 24 GB runs Qwen3 8B or gpt-oss 20B comfortably. 48 GB or more runs Qwen3 30B. Pre-flight checks each model against your Mac's memory. |
| **Storage** | The internal SSD for models (they load faster from it), plus one or more external drives for the rest. SSDs over USB-C or Thunderbolt are best. Hard drives are fine for large archives such as Survivor Library or Project Gutenberg. |
| **UPS** | A UPS that reports to macOS over USB, sized to run the Mac, the drives **and the router** for at least 15 minutes. Without the router, nobody can reach the Mac. |
| **Network** | Ethernet from the Mac to the router. Wi-Fi works, but Ethernet is faster and doesn't depend on Wi-Fi settings after a restart. |

Starter kits give a sense of the space you'll need: 128 GB for the Pocket kit, 512 GB for Household, 2 TB for Community
and 8 TB for Archive. Pre-flight shows exactly what your selection needs before anything downloads.

## Before installing

1. **Update macOS** to version 26 or later (System Settings > General > Software Update).
2. **Use an administrator account** to install and manage Restock. Restock creates its own hidden service account,
   `_restock`, to run the daemon. You don't need to create one.
3. **Decide about automatic macOS updates.** Restock recovers from the restarts updates cause, but an update can still
   interrupt a long download. Leave "Install Security Responses and system files" on. Consider installing major macOS
   updates by hand.

## Install Restock

1. Install Restock from the DMG (drag it to Applications), or with Homebrew:

   ```sh
   brew install --cask restock
   ```

2. Open Restock. It appears in the menu bar.
3. When macOS asks, allow Restock's background item in **System Settings > General > Login Items & Extensions >
   Allow in the Background**. This lets `restockd` run as a system daemon that starts before login. Restock also needs
   your administrator password once to install its helper.
4. Follow the onboarding wizard: choose drives, run the readiness checklist, choose a starter kit and review the
   storage plan.

## Unattended recovery checklist

After a power cut, the Mac must start, mount its drives and start Restock with no one there to log in. Each item below
is checked by the readiness checklist. Items marked **auto** can be applied from the wizard. The others need you.

### 1. Turn FileVault off (you)

With FileVault on, a Mac that restarts stops at a screen asking for a password before it loads macOS, and nothing runs
until someone types it. A server that has to recover alone can't use FileVault.

- Turn it off in **System Settings > Privacy & Security > FileVault**, or run `sudo fdesetup disable`.
- Check with `fdesetup status`, which should say `FileVault is Off.`
- Decryption runs in the background and can take a while. The Mac stays usable.

> **What this means.** Anyone who takes the Mac can read its internal disk. Restock's content is public, so that is
> usually fine. Don't keep personal files on this Mac unencrypted. Restock's Phase 2 vault encrypts personal documents
> with its own key, independent of FileVault.

Apple-silicon Macs still have Activation Lock and the Secure Enclave, so a stolen Mac can't simply be reset and reused.

### 2. Restart after a power failure (auto)

```sh
sudo pmset -a autorestart 1
```

This is the same as **System Settings > Energy > Start up automatically after a power failure**. Check with
`pmset -g | grep autorestart`. A Mac laptop rides through power cuts on its battery instead, so it is a poor fit for an
unattended server.

### 3. Don't sleep (auto)

```sh
sudo pmset -a sleep 0 disksleep 0 womp 1
```

- `sleep 0` keeps the Mac awake so it serves the LAN and runs schedules on time.
- `disksleep 0` keeps drives spinning, so the first page after a quiet spell doesn't stall.
- `womp 1` turns on wake for network access.

The display can still sleep. In System Settings this is **Energy > Prevent automatic sleeping when the display is off**
and **Wake for network access**.

### 4. Mount external drives before login (auto)

macOS normally mounts external drives only once someone logs in. Restock's drives must mount at boot:

```sh
sudo defaults write /Library/Preferences/SystemConfiguration/autodiskmount AutomountDisksWithoutUserLogin -bool true
```

Check with
`defaults read /Library/Preferences/SystemConfiguration/autodiskmount AutomountDisksWithoutUserLogin`, which should
print `1`. If your Mac has **System Settings > Privacy & Security > Allow accessories to connect** (Mac laptops do),
set it to **Always**, or drives won't connect until the Mac is unlocked.

### 5. Shut down cleanly on UPS power (auto)

With a UPS connected over USB, macOS shows its battery and can shut down before the battery runs out:

```sh
sudo pmset -u haltlevel 20 haltremain 10
```

This shuts down at 20% battery or 10 minutes remaining, whichever comes first. When mains power returns, the UPS powers
the Mac again and `autorestart` starts it. Some UPS units need "restart on power return" turned on in their own
settings.

### 6. Give the Mac a fixed address (you)

In your router's admin page, add a DHCP reservation for the Mac, which some routers call a static lease. The address in
QR codes, bookmarks and printed signs then never changes. Restock shows the Mac's address and MAC address on its
Sharing page so you can copy them. Then tick **I've reserved this address** in the checklist. `restockd` records the
address you confirmed and warns if the Mac later gets a different one. Setting a manual address in System Settings →
Network also passes, with no confirmation needed.

### 7. Allow the gateway through the firewall (auto)

If the macOS firewall is on (recommended), allow `restockd`:

```sh
sudo /usr/libexec/ApplicationFirewall/socketfilterfw --add /Applications/Restock.app/Contents/MacOS/restockd
sudo /usr/libexec/ApplicationFirewall/socketfilterfw --unblockapp /Applications/Restock.app/Contents/MacOS/restockd
```

Stealth mode can stay on. Restock only answers HTTP on its gateway port.

### What the readiness checklist checks

| Check | How Restock checks it | Pass |
|---|---|---|
| FileVault | `fdesetup status` | Off |
| Restart after power failure | `pmset -g` | `autorestart 1` |
| Sleep | `pmset -g` | `sleep 0` and `disksleep 0` |
| Drives mount before login | `autodiskmount` preference | `AutomountDisksWithoutUserLogin` is true |
| UPS | `pmset -g batt` and `pmset -g ups` | A UPS is reported, with a halt level set |
| Background item | `SMAppService` status | Enabled |
| Firewall | `socketfilterfw --getappblocked` | `restockd` not blocked |
| Fixed address | `ipconfig getsummary` on the default-route interface; the router's lease isn't visible, so you confirm a reservation | A manual address, or a confirmed reservation that still matches |
| Stockpile drives | Each volume in the stock list is mounted with ownership on | All mounted |

## Stockpile drives

- **Format** external drives as APFS. Disk Utility is easiest. From the command line, check the disk number first with
  `diskutil list`, because this erases the whole drive:

  ```sh
  diskutil eraseDisk APFS RestockA GPT /dev/diskN
  ```

- **Add the drive** in Restock (onboarding, or **Storage > Add drive**). Restock creates a `Restock/` folder owned by
  its service account and turns on ownership for the volume (`diskutil enableOwnership`). It also excludes its staging
  folder from Spotlight and Time Machine.
- **Models** go on the internal SSD by default. All models must be on one drive.
- **Moving a drive** to another Restock Mac: plug it in and choose **Adopt** in the Storage view. Its contents join the
  stock list without downloading again.
- **Unplugging a drive** takes its items offline. Nothing is deleted, and they come back when the drive does. Eject
  drives from Restock's Storage view first so no restock is writing to them.

## Network

- Keep the Mac and the router on the UPS. In an outage, the router still hands out addresses and carries traffic even
  with no internet.
- Restock advertises itself as `restock.local`. Most phones and laptops resolve it. For the ones that don't, use the IP
  address or the QR code on the Sharing page, or print the QR code and stick it near the router.
- To make the Mac's own name match, set its local hostname:

  ```sh
  sudo scutil --set LocalHostName restock
  ```

- Sharing is off until you turn it on in the menu bar, or until **Share automatically when the internet is down**
  turns it on. That setting is on by default and waits for 5 minutes offline, but it only acts on a network you've
  marked as home: mark yours during setup or with **This is my home network** in **Sharing**. Restock recognises the
  network by your router, so it needs no Location permission. Restock doesn't create a Wi-Fi network; it uses your
  router's.
- Restock uses port 80. If something else on the Mac already uses port 80, Restock falls back to 8080 and shows the
  full address, for example `http://restock.local:8080`.

## The offline drill

Run the drill after stocking, and again every few months. It proves that everything works with no internet.

1. In the menu bar, open **Readiness > Offline drill** and click **Start**.
2. When asked, unplug the cable between your router and your modem, or turn the modem off. Leave the router on.
3. Restock waits for its connectivity check to report *offline*. If automatic sharing is on and this is your home
   network, it turns sharing on after the delay you set.
4. Restock runs the full readiness check: every service, every portal page, every book, every map, a place search and
   an Ask question, all through the gateway.
5. Check from a phone on your Wi-Fi: open `http://restock.local`, search the library, open the map, find the nearest
   pharmacy and ask a question.
6. Reconnect the modem. Restock records the result in **Readiness > History**.

For a full test, also cut the power to the Mac and router at the wall (with the UPS unplugged from mains), let the UPS
shut the Mac down, restore power, and check that the portal comes back on its own.

## Maintenance

| How often | What |
|---|---|
| Weekly | Glance at the menu bar for alerts: failed restocks, drives filling up, services restarting |
| Monthly | Run the quick readiness check. Look at **Storage > Trend** to see how fast the stockpile is growing |
| Every few months | Run the offline drill and the power-cut test |
| Every 3–5 years | Replace the UPS battery. Most UPS units warn when the battery fails its self-test |
| When a drive fills | Pre-flight skips restocks that no longer fit and tells you. Choose smaller variants, move items to another drive or add a drive |

## Troubleshooting

| Symptom | Likely cause | Fix |
|---|---|---|
| After a power cut, the Mac sits at a login or password screen and the portal is down | FileVault is on | Turn FileVault off (step 1) |
| The Mac stays off after a power cut | `autorestart` is off, the UPS didn't restore power, or it's a laptop | Step 2, and check the UPS's own "restart on power return" setting |
| Items on an external drive are *offline* after a restart | The drive didn't mount before login | Step 4, and check *Allow accessories to connect* if your Mac has it |
| Phones can't open `restock.local` | The device doesn't resolve `.local` names | Use the IP address or QR code from the Sharing page |
| Nobody on the LAN can connect, but the portal works on the Mac | Sharing is off, or the firewall is blocking `restockd` | Turn sharing on, and check step 7 |
| Restock uses port 8080 | Another app on the Mac uses port 80 | Quit that app, or keep using `:8080` |
| Ask is very slow | The model is too big for memory, or is running on the CPU | Pick a smaller model (pre-flight shows which fit). Check the Ask status in the menu bar |
| Restocks show *waiting for internet* | The connectivity check sees no internet | Expected during an outage. They run when it returns |
| Restocks are *skipped* for space | A new version is bigger than the space left | Follow the alert's suggestions: a smaller variant, another drive, or remove something |
