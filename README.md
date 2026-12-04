# DoubleTake

DoubleTake mirrors your desktop and audio to Apple TV, Mac, and other
compatible AirPlay receivers on your local network. It supports Linux Mint,
Ubuntu, and Windows. This repository builds on the
[original Doubletake project](https://github.com/omarroth/doubletake).

## Linux Mint and Ubuntu

The Linux x86-64 installer supports Ubuntu 24.04+ and Linux Mint 22+.
Open `doubletake-linux-amd64.deb` with your package installer, or install it
from a terminal:

```sh
sudo apt install ./doubletake-linux-amd64.deb
```

Installation adds **DoubleTake** to your application menu. Press the Windows
(Super) key, type **DoubleTake**, and press Enter. Run `doubletake` in a
terminal to use the CLI.

The portable `doubletake-linux-amd64.tar.gz` archive can be extracted and run
directly with `./doubletake-gui`. For the portable or source build, install the
runtime dependencies:

```sh
sudo apt install libwayland-client0 libwayland-cursor0 libx11-xcb1 libxkbcommon-x11-0 \
  libegl1 libgles2 libffi8 libxcursor1 libvulkan1 libxi6 gstreamer1.0-tools \
  gstreamer1.0-plugins-base gstreamer1.0-plugins-good \
  gstreamer1.0-plugins-bad gstreamer1.0-plugins-ugly pulseaudio-utils x11-xserver-utils
```

On Wayland, also install `gstreamer1.0-pipewire` and use the ScreenCast portal
for your desktop environment. Ubuntu GNOME uses `xdg-desktop-portal-gnome`.
Choose the screen to share when the desktop prompts you. On X11, DoubleTake
captures the primary screen. Audio capture uses the monitor of your default
PulseAudio or PipeWire-Pulse output, and local playback continues while streaming.

To install from source for your user, install Go 1.27+ and run:

```sh
sudo apt install build-essential pkg-config libwayland-dev libx11-xcb-dev libxkbcommon-x11-dev \
  libegl-dev libgles-dev libffi-dev libxcursor-dev libvulkan-dev libxi-dev desktop-file-utils
make install PREFIX="$HOME/.local" DATADIR="${XDG_DATA_HOME:-$HOME/.local/share}"
```

This also adds the application menu entry. Use `make uninstall` with the same
`PREFIX` and `DATADIR` to remove the source installation.

## Windows

Install FFmpeg. FFmpeg can be on `PATH` or
next to the DoubleTake executables. Install FFmpeg with WinGet:

```powershell
winget install --id Gyan.FFmpeg --exact
```

Open `doubletake.exe`. It installs itself the first time:

- It copies itself to `%LOCALAPPDATA%\Programs\DoubleTake`, together with
  `doubletake-cli.exe`, `doubletake-ctl.exe` and `ffmpeg.exe` when they are
  in the same folder.
- It adds **DoubleTake** to the Start menu and the desktop, and an entry
  under **Settings > Apps** to uninstall it.
- It does not start with Windows and needs no administrator rights.

Opening any `doubletake.exe` later starts the installed copy when it is the
identical build. When a different version is installed, DoubleTake shows both
version numbers (and warns when the copy you opened is older) and asks whether
to install this copy permanently in its place or run it once without installing
(portable). The installed copy must be closed before it can be replaced. To run
a build where it is without being asked, start it with `--portable` or set
`DOUBLETAKE_PORTABLE=1`.

### Updates

The installed app checks this repository's latest GitHub release shortly after
it starts and every six hours after that. When a newer version is out, an
**Update to …** button appears in the top bar. DoubleTake updates only when you
click it and confirm. It then:

- downloads `doubletake.exe` (and `doubletake-cli.exe` if that is installed)
  from GitHub over HTTPS, and keeps the files only if their size and SHA-256
  checksum match the release;
- checks that the download is a Windows program for this computer and reports
  the release's version number;
- closes, which stops active streams, moves the new files into place, and keeps
  the old ones;
- starts the new version and waits for its window to open. If it does not open
  within 90 seconds, DoubleTake puts the old files back, restarts the previous
  version, says so, and does not offer that version again.

A portable copy does not update itself; its button opens the release page.
Development builds never check for updates. The releases are not code signed,
so an update is trusted as much as this GitHub repository.
Uninstalling removes the installed files and shortcuts and keeps your saved
pairings in `%APPDATA%\doubletake`.

Run `.\doubletake-cli.exe` to use receiver discovery from PowerShell.

To build from source, install Go 1.27 or newer and run `.\build.ps1` in
PowerShell. The app, CLI, control tool, and diagnostic receiver are built in
`bin\`.

On supported Windows versions, DoubleTake captures the system mix independently
of the default speakers. It mutes the local playback endpoint during audio
mirroring and restores its previous mute state when capture ends.

## Desktop controls

The desktop app follows the system language and supports English and German.
Set `DOUBLETAKE_LANG=en` or `DOUBLETAKE_LANG=de` before launching to override it.

Choose a receiver and enter its pairing PIN or configured password if prompted.
DoubleTake saves pairing credentials for later connections. Receiver audio
starts muted. Use the speaker button or volume slider to enable it.

Click **Freeze** or **Unfreeze**, then press **Enter** to apply it. On Windows
and Linux X11, Enter works while another app has focus. On Wayland, press
Enter in the DoubleTake window. Press Escape in DoubleTake to cancel.

## Cloudflare DNS (Windows, experimental)

The **Use Cloudflare DNS** button in the top bar switches this computer's
connected network adapters to Cloudflare's resolvers (`1.1.1.1`, `1.0.0.1` and
their IPv6 addresses). On Windows 11 it also turns on DNS over HTTPS for them,
with plaintext fallback off, so lookups are encrypted. This is experimental:
DoubleTake shows a warning before every change, and Windows asks for
administrator permission. The change stays on after DoubleTake closes. Press
the button again to restore the previous DNS servers. If a network adapter
connected later (or one changed in Windows Settings) is not on Cloudflare, the
button reads **Cloudflare DNS partly on**; pressing it restores everything
DoubleTake changed.

It changes only this computer, not your router or other devices, and AirPlay
mirroring works the same either way. On some networks, such as hotel or
airport Wi-Fi with a sign-in page, encrypted DNS can stop pages from loading.
Turn it off there.

The administrator step runs fixed PowerShell scripts from the Windows system
folder, without the user's profile or module paths. The previous settings are
saved under `HKLM\SOFTWARE\DoubleTake\CloudflareDNS`, which only
administrators can write, and are deleted when they are restored. Restoring
changes only the adapters DoubleTake switched, including ones that are
unplugged at the time, and leaves alone any adapter whose DNS servers were
changed by someone else in the meantime.

## Command-line options

When discovery misses a receiver, connect directly using its address. The
default AirPlay port is `7000`. Use `-port` for a different port, `-no-audio` for
video only, and `-pair` to pair again. Run the CLI with `-help` for all options.

```sh
./doubletake -target 192.168.1.77 -no-audio
```

```powershell
.\doubletake-cli.exe -target 192.168.1.77 -no-audio
```

For a receiver with a fixed password, set `DOUBLETAKE_CODE` in the CLI's
environment before connecting.

## Test without an Apple TV

On Linux, run the bundled diagnostic receiver and the CLI in separate terminals:

```sh
./doubletake-test-receiver -profile appletv3 -listen 127.0.0.1:7000
./doubletake -target 127.0.0.1 -port 7000 -test -no-audio
```

On Windows, build from source and run these commands in separate PowerShell
windows from the repository root:

```powershell
.\bin\doubletake-test-receiver.exe -profile appletv3 -listen 127.0.0.1:7000
.\bin\doubletake-cli.exe -target 127.0.0.1 -port 7000 -test -no-audio
```

The diagnostic receiver reports protocol activity and packet counts.
