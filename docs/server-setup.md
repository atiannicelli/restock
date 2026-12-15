# Setting up a Snug Harbor server

Snug Harbor works best on a dedicated Mac that stays on, restarts on its own after a power cut and serves the stores
before anyone logs in. This guide covers the hardware, the macOS settings and the drills that make that work.
Snug Harbor's onboarding wizard runs a **server-seaworthy checklist** that checks each of these settings and can apply most
of them for you. The commands below are what it runs, for anyone who wants to do it by hand or check its work.

- [Hardware](#hardware)
- [Before installing](#before-installing)
- [Install Snug Harbor](#install-snug-harbor)
- [Unattended recovery checklist](#unattended-recovery-checklist)
- [Stores drives](#stores-drives)
- [Media](#media)
- [Network](#network)
- [The offline drill](#the-offline-drill)
- [Maintenance](#maintenance)
- [Troubleshooting](#troubleshooting)

## Hardware

| Part | Recommendation |
|---|---|
| **Mac** | Any Apple-silicon Mac running macOS 26 or later. A Mac mini is ideal: small, quiet, about 5–10 W at idle, and it can restart on its own after a power cut. A laptop works but can't restart on its own after a power failure. |
| **Memory** | 16 GB runs the library, maps and a small AI model (Qwen3 4B). 24 GB runs Qwen3 8B or gpt-oss 20B comfortably. 48 GB or more runs Qwen3 30B. Stow plan checks each model against your Mac's memory. |
| **Storage** | The internal SSD for models (they load faster from it), plus one or more external drives for the rest. SSDs over USB-C or Thunderbolt are best. Hard drives are fine for large archives such as Survivor Library or Project Gutenberg, and for films and music. |
| **UPS** | A UPS that reports to macOS over USB, sized to run the Mac, the drives **and the router** for at least 15 minutes. Without the router, nobody can reach the Mac. |
| **Network** | Ethernet from the Mac to the router. Wi-Fi works, but Ethernet is faster and doesn't depend on Wi-Fi settings after a restart. |

Loadouts give a sense of the space you'll need: 128 GB for the Pocket loadout, 512 GB for Household, 2 TB for Community
and 8 TB for Archive. Stow plan shows exactly what your selection needs before anything downloads.

## Before installing

1. **Update macOS** to version 26 or later (System Settings > General > Software Update).
2. **Use an administrator account** to install and manage Snug Harbor. Snug Harbor creates its own hidden service account,
   `_harbor`, to run the daemon. You don't need to create one.
3. **Decide about automatic macOS updates.** Snug Harbor recovers from the restarts updates cause, but an update can still
   interrupt a long download. Leave "Install Security Responses and system files" on. Consider installing major macOS
   updates by hand.

## Install Snug Harbor

1. Install Snug Harbor from the DMG (drag it to Applications), or with Homebrew:

   ```sh
   brew install --cask resupply
   ```

2. Open Snug Harbor. It appears in the menu bar.
3. When macOS asks, allow Snug Harbor's background item in **System Settings > General > Login Items & Extensions >
   Allow in the Background**. This lets `harbord` run as a system daemon that starts before login. Snug Harbor also needs
   your administrator password once to install its helper.
4. Follow the onboarding wizard: choose drives, run the seaworthy checklist, choose a loadout and review the
   stow plan.

## Unattended recovery checklist

After a power cut, the Mac must start, mount its drives and start Snug Harbor with no one there to log in. Each item below
is checked by the seaworthy checklist. Items marked **auto** can be applied from the wizard. The others need you.

### 1. Turn FileVault off (you)

With FileVault on, a Mac that restarts stops at a screen asking for a password before it loads macOS, and nothing runs
until someone types it. A server that has to recover alone can't use FileVault.

- Turn it off in **System Settings > Privacy & Security > FileVault**, or run `sudo fdesetup disable`.
- Check with `fdesetup status`, which should say `FileVault is Off.`
- Decryption runs in the background and can take a while. The Mac stays usable.

> **What this means.** Anyone who takes the Mac can read its internal disk. Snug Harbor's content is public, so that is
> usually fine. Don't keep personal files on this Mac unencrypted. Snug Harbor's Phase 2 vault encrypts personal documents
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

macOS normally mounts external drives only once someone logs in. Snug Harbor's drives must mount at boot:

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
QR codes, bookmarks and printed signs then never changes. Snug Harbor shows the Mac's address and MAC address on its
Sharing page so you can copy them. Then tick **I've reserved this address** in the checklist. `harbord` records the
address you confirmed and warns if the Mac later gets a different one. Setting a manual address in System Settings →
Network also passes, with no confirmation needed.

### 7. Allow the gateway through the firewall (auto)

If the macOS firewall is on (recommended), allow `harbord`:

```sh
sudo /usr/libexec/ApplicationFirewall/socketfilterfw --add /Applications/SnugHarbor.app/Contents/MacOS/harbord
sudo /usr/libexec/ApplicationFirewall/socketfilterfw --unblockapp /Applications/SnugHarbor.app/Contents/MacOS/harbord
```

Stealth mode can stay on. Snug Harbor only answers HTTP on its gateway port.

### What the seaworthy checklist checks

| Check | How Snug Harbor checks it | Pass |
|---|---|---|
| FileVault | `fdesetup status` | Off |
| Restart after power failure | `pmset -g` | `autorestart 1` |
| Sleep | `pmset -g` | `sleep 0` and `disksleep 0` |
| Drives mount before login | `autodiskmount` preference | `AutomountDisksWithoutUserLogin` is true |
| UPS | `pmset -g batt` and `pmset -g ups` | A UPS is reported, with a halt level set |
| Background item | `SMAppService` status | Enabled |
| Firewall | `socketfilterfw --getappblocked` | `harbord` not blocked |
| Fixed address | `ipconfig getsummary` on the default-route interface; the router's lease isn't visible, so you confirm a reservation | A manual address, or a confirmed reservation that still matches |
| Stores drives | Each dock in the store list is mounted with ownership on | All mounted |

## Stores drives

- **Format** external drives as APFS. Disk Utility is easiest. From the command line, check the disk number first with
  `diskutil list`, because this erases the whole drive:

  ```sh
  diskutil eraseDisk APFS HarborA GPT /dev/diskN
  ```

- **Add the drive** in Snug Harbor (onboarding, or **Storage > Add drive**). Snug Harbor creates a `SnugHarbor/` folder owned by
  its service account and turns on ownership for the dock (`diskutil enableOwnership`). It also excludes its staging
  folder from Spotlight and Time Machine.
- **Full Disk Access** is needed. macOS blocks Snug Harbor's background service from writing to removable drives until
  Snug Harbor has it, and **Use for Snug Harbor** then fails with `Operation not permitted`. Add Snug Harbor in
  **System Settings > Privacy & Security > Full Disk Access**, then try again. The app's error message has a button
  that opens that pane, and you can grant it before adding a drive. An ad-hoc signed local build may need to be added
  again after each update.
- **Models** go on the internal SSD by default. All models must be on one drive.
- **Moving a drive** to another Snug Harbor Mac: plug it in and choose **Adopt** in the Storage view. Its contents join the
  store list without downloading again.
- **Unplugging a drive** takes its items offline. Nothing is deleted, and they come back when the drive does. Eject
  drives from Snug Harbor's Storage view first so no resupply is writing to them.

## Media

Snug Harbor runs [Jellyfin](https://jellyfin.org) for the household's films, TV, music and audiobooks. Add it in **Settings
› Media**. Snug Harbor installs it, sets it up and keeps it updated; you add the files.

- **Put media on an external drive.** Films and TV fill a 256 GB internal disk within a few dozen titles, and the
  stores needs that room too. Snug Harbor suggests an external drive when you add Jellyfin. If Jellyfin is on the
  internal disk and you add an external drive later, Settings › Media offers to move it there. Moving Jellyfin doesn't
  move your files; move them across in Finder.
- **The media folders** are `SnugHarbor/Media/` on the drive you chose, or `/Users/Shared/SnugHarbor/Media/` on the internal
  disk. Each has `Movies`, `TV`, `Music` and `Audiobooks` folders, one for each Jellyfin library. **Show in Finder** in
  Settings › Media opens them. Any administrator on the Mac can add, rename and delete files there, and they appear
  in Jellyfin a minute or two after they finish copying. Jellyfin finds films and shows most reliably when they follow
  its [naming guide](https://jellyfin.org/docs/general/server/media/movies/), for example
  `Movies/Spirited Away (2001)/Spirited Away (2001).mkv` and `TV/Bluey (2018)/Season 01/Bluey S01E01.mkv`.
- **Accounts.** Snug Harbor creates Jellyfin's admin account with a random password; **Save Password to Keychain** in
  Settings › Media puts it in your login keychain. Add each person under **People** to give them their own account,
  so Jellyfin remembers where they are in a film. Snug Harbor shows their password once, with a QR code that opens Jellyfin
  on their phone. Anyone on the network can also sign in as **Household** and leave the password empty.
- **The Jellyfin apps** for iPhone, Android, Apple TV and other TVs find the server at `http://harbor.local/media`,
  or at the IP address shown in Settings › Media and on the portal's Media page.
- **Upgrades.** Snug Harbor keeps Jellyfin up to date with the other runtimes. Before it switches to another version, it
  backs up Jellyfin's accounts, libraries and watch logbook, and keeps the previous version. A new major version waits
  for you to approve it in Settings › Media. If something's wrong after an upgrade, **Roll Back** goes back to the
  previous version and its data.

### Time Machine

Snug Harbor doesn't back up your media; Time Machine should. Snug Harbor checks Time Machine at most once an hour and warns,
in Settings › Media and with a **Media isn't backed up** alert, when:

- Time Machine has no backup destination (`tmutil destinationinfo`);
- the last backup finished more than 7 days ago (`tmutil latestbackup`);
- the media folders or Jellyfin's data are excluded from backups (`tmutil isexcluded`).

Time Machine leaves external drives out of backups by default. If your media is on one, remove that drive from the
excluded items in **System Settings > General > Time Machine > Options**, and use a backup drive at least as big as
your media. Snug Harbor only reads Time Machine's settings; it never changes them.

### Photos

Immich, the photo library, runs on Apple's `container` runtime (Phase 3).

- **Install.** Click **Add Immich…** in Settings › Photos, then **Install Container Runtime** in Settings › Photos. Snug Harbor checks that
  the package is the exact release it expects, signed by Apple, before installing it; macOS asks for your password.
  Snug Harbor stows Immich's container images, the runtime's guest kernel and the machine-learning models, so Photos can
  be rebuilt with no internet.
- **Memory.** Immich's containers use up to about 6.3 GB together. Snug Harbor keeps that free when it checks whether a chat
  model fits, so on a 16 GB Mac it offers smaller models while Photos is on.
- **The library** is the `Photos` folder next to `Movies` on the media drive. Snug Harbor keeps Immich's database on the
  internal disk.
- **Accounts.** Snug Harbor creates Immich's admin account; **Save Password to Keychain** in Settings › Photos keeps its
  password. Each person under **People** in Settings › Media also gets an Immich account with the same password,
  signing in with their name at `harbor.local`, for example `sam@harbor.local`.
- **The Immich app** for iPhone and Android connects to `http://harbor.local:2283`, or the IP address and port shown
  in Settings › Photos and on the portal's Photos page. Turn on backup in the app to copy the phone's photos to the
  Mac whenever it's on the home Wi-Fi.
- **Upgrades** work like Jellyfin's: Snug Harbor saves Immich's database before switching versions, a new major version
  waits for your approval, and **Roll Back to …** restores it. Runtime updates also wait for you: **Update to …** in
  Settings › Photos stops Photos while it installs.
- **Backups.** The Time Machine checks above also cover the photo library and Immich's database copies, and warn with a
  **Media isn't backed up** alert.

### Automatic login for Photos

Snug Harbor starts Immich at boot, before anyone logs in. If the container runtime can't start yet (for example because
macOS hasn't set up the session it needs), Photos waits and starts when you log in. The seaworthy checklist then
suggests turning on automatic login (**System Settings > Users & Groups > Automatically log in as**) so Photos comes
back on its own after a power cut, and the portal's Photos page says Photos starts when the admin logs in. Automatic
login needs FileVault off, which step 1 already requires.

The trade-off: after a restart, anyone at the Mac has your logged-in desktop until the screen locks. If you turn
automatic login on, set the screen to lock soon after (**System Settings > Lock Screen**). Everything else in Snug Harbor,
Jellyfin included, starts at boot without it.

## Network

- Keep the Mac and the router on the UPS. In an outage, the router still hands out addresses and carries traffic even
  with no internet.
- Snug Harbor advertises itself as `harbor.local`. Most phones and laptops resolve it. For the ones that don't, use the IP
  address or the QR code on the Sharing page, or print the QR code and stick it near the router.
- To make the Mac's own name match, set its local hostname:

  ```sh
  sudo scutil --set LocalHostName resupply
  ```

- **Share on the network** in **Sharing** decides when sharing is on. **Always on home networks**, the default, shares
  whenever the Mac is on your home network, so the household uses the portal and Jellyfin every day. **Only during an
  outage** shares once the internet has been down for 5 minutes. **Off** shares only when you switch it on in the menu
  bar.
- Snug Harbor only shares by itself on a network you've marked as home: mark yours during setup or with **This is my home
  network** in **Sharing**. Snug Harbor recognises the network by your router, so it needs no Location permission. Snug Harbor
  doesn't create a Wi-Fi network; it uses your router's.
- Snug Harbor uses port 80. If something else on the Mac already uses port 80, Snug Harbor falls back to 8080 and shows the
  full address, for example `http://harbor.local:8080`.

## The offline drill

Run the drill after stowing, and again every few months. It proves that everything works with no internet.

1. In the menu bar, open **Seaworthiness > Offline drill** and click **Start**.
2. When asked, unplug the cable between your router and your modem, or turn the modem off. Leave the router on.
3. Snug Harbor waits for its connectivity check to report *offline*. On your home network, sharing is already on with
   **Always on home networks**, and turns on after the delay you set with **Only during an outage**.
4. Snug Harbor runs the full seaworthy check: every service, every portal page, every book, every map, a place search and
   an Ask question, all through the gateway.
5. Check from a phone on your Wi-Fi: open `http://harbor.local`, search the library, open the map, find the nearest
   pharmacy and ask a question.
6. Reconnect the modem. Snug Harbor records the result in **Seaworthiness > Logbook**.

For a full test, also cut the power to the Mac and router at the wall (with the UPS unplugged from mains), let the UPS
shut the Mac down, restore power, and check that the portal comes back on its own.

## Maintenance

| How often | What |
|---|---|
| Weekly | Glance at the menu bar for alerts: failed resupplies, drives filling up, services restarting, media not backed up |
| Monthly | Run the quick seaworthy check. Look at **Storage > Trend** to see how fast the stores are growing |
| Every few months | Run the offline drill and the power-cut test |
| Every 3–5 years | Replace the UPS battery. Most UPS units warn when the battery fails its self-test |
| When a drive fills | Stow plan skips resupplies that no longer fit and tells you. Choose smaller variants, move items to another drive or add a drive |

## Troubleshooting

| Symptom | Likely cause | Fix |
|---|---|---|
| After a power cut, the Mac sits at a login or password screen and the portal is down | FileVault is on | Turn FileVault off (step 1) |
| The Mac stays off after a power cut | `autorestart` is off, the UPS didn't restore power, or it's a laptop | Step 2, and check the UPS's own "restart on power return" setting |
| Items on an external drive are *offline* after a restart | The drive didn't mount before login | Step 4, and check *Allow accessories to connect* if your Mac has it |
| **Use for Snug Harbor** on a drive fails with `Operation not permitted` | macOS blocks Snug Harbor's background service from removable drives until Snug Harbor has Full Disk Access | Turn Snug Harbor on in **System Settings › Privacy & Security › Full Disk Access**, then try again |
| Books on an external drive show *not found* in the Library, or an alert says the library can't open a book | The library server (`kiwix-serve`) runs from a signed copy so it can use Snug Harbor's Full Disk Access. If the copy couldn't be signed (the log says so), macOS checks the downloaded `kiwix-serve` on its own | Check that Snug Harbor has Full Disk Access and restart the daemon. If the alert persists, add the `kiwix-serve` path named in the alert to **Full Disk Access** |
| Phones can't open `harbor.local` | The device doesn't resolve `.local` names | Use the IP address or QR code from the Sharing page |
| Nobody on the LAN can connect, but the portal works on the Mac | Sharing is off, or the firewall is blocking `harbord` | Turn sharing on, and check step 7 |
| Sharing doesn't turn on by itself at home | The network isn't marked as home, **Share on the network** is **Off**, or you switched sharing off by hand | Mark the network with **This is my home network**, check the setting, or switch sharing on. With **Always on home networks**, switching sharing off by hand keeps it off until you switch it on again or the Mac joins another network |
| A Jellyfin app can't find the server | The app doesn't resolve `.local` names, or the address is missing `/media` | Enter the IP address with `/media`, for example `http://192.168.1.20/media`, as shown on the portal's Media page |
| New files don't appear in Jellyfin | They're outside the media folders, or Jellyfin doesn't recognise their names | Check they're under `SnugHarbor/Media/`, follow Jellyfin's naming guide, and run **Scan All Libraries** in Jellyfin's dashboard |
| Snug Harbor uses port 8080 | Another app on the Mac uses port 80 | Quit that app, or keep using `:8080` |
| Ask is very slow | The model is too big for memory, or is running on the CPU | Pick a smaller model (stow plan shows which fit). Check the Ask status in the menu bar |
| Resupplies show *waiting for internet* | The connectivity check sees no internet | Expected during an outage. They run when it returns |
| Resupplies are *skipped* for space | A new version is bigger than the space left | Follow the alert's suggestions: a smaller variant, another drive, or remove something |
