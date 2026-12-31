# Desktop keyboard and mouse input (Linux)

`keyboard_type`, `keyboard_shortcut`, `mouse_move`, `mouse_click` and `mouse_scroll` use
[ydotool](https://github.com/ReimuNotMoe/ydotool) on every desktop (Wayland or X11). It needs
version 1.0 or newer (some distributions still ship 0.1.x, which has a different syntax).

## Setup

Release installs bundle ydotool and `ydotoold` for x86_64 and ARM64. The installer asks whether
to enable desktop input. It is off by default, also on desktop machines: answer yes to enable it (an
earlier yes stays the default). If you accept, it puts the binaries in `~/.toolsmith/bin`, runs the daemon as the
`toolsmith-ydotoold.service` user service and asks for sudo to add
`/etc/udev/rules.d/60-toolsmith-uinput.rules` (plus `/etc/modules-load.d/toolsmith-uinput.conf`, which
loads the `uinput` module at boot). That rule lets the logged-in desktop user (and any
program running as that user) send input. If you decline, there is no sudo, daemon or udev rule.

- The answer is saved in `~/.toolsmith/config/desktop-input.json`; `toolsmith update` follows it
  and never asks for sudo.
- Without a terminal the installer does not enable it, unless it was already enabled.
- Turn it on later with `toolsmith setup-input`.
- Set `TOOLSMITH_SKIP_DESKTOP_INPUT=1` to skip the question and setup in unattended installs.
- Updating from a version without the bundle: run `toolsmith update` twice (the first run still
  uses the old updater, which skips the bundle), then `toolsmith setup-input`.

Branch and source installs have no bundle. Set it up yourself (these change system permissions):

1. Install the package, for example `sudo pacman -S ydotool` on Arch.
2. Give the desktop user access to `/dev/uinput` (root-only by default):

   ```sh
   echo uinput | sudo tee /etc/modules-load.d/uinput.conf && sudo modprobe uinput
   echo 'KERNEL=="uinput", SUBSYSTEM=="misc", TAG+="uaccess", OPTIONS+="static_node=uinput"' |
     sudo tee /etc/udev/rules.d/60-uinput.rules
   sudo udevadm control --reload-rules && sudo udevadm trigger /dev/uinput
   ```

3. Start the daemon: `systemctl --user enable --now ydotool.service`.

Toolsmith looks for the daemon socket in `$YDOTOOL_SOCKET`, or else
`$XDG_RUNTIME_DIR/.ydotool_socket` and `/tmp/.ydotool_socket`. It does not need a restart.

## Limits

- Typing through ydotool is ASCII only and assumes a US keyboard layout. `wtype` or
  `xdotool` is used for Unicode only when ydotool itself is unavailable.
- Absolute `mouse_move` is only accurate without pointer acceleration. On Hyprland:

  ```lua
  hl.device({ name = "ydotoold-virtual-device-1", accel_profile = "flat", sensitivity = 0 })
  ```

  Use the name listed under mice in `hyprctl devices`; it usually ends in `-1`. Coordinates on scaled or multi-monitor
  layouts should be confirmed with `screenshot`.

## Without ydotool

| Fallback | Works for |
| --- | --- |
| `wtype` (Wayland, not GNOME or KDE) | keyboard |
| `xdotool` (X11) | keyboard and mouse |

All shortcuts, including compositor-bound shortcuts, are sent as real keyboard events through
`ydotool`. Toolsmith never reads Hyprland binds or invokes `hyprctl` for desktop input.
