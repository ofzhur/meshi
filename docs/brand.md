<!--
Copyright 2026 Oleg Zhurko
Author: Oleg Zhurko <oleg@zhurko.de>
SPDX-License-Identifier: Apache-2.0
-->

# Brand

meshi has a mascot: **Benihime**, a Shiba Inu. At home she is called
meshi, and the project is named after her, for want of a better idea.
The name has no other meaning, and no connection to other projects. In
the UI she runs the datacenter's mission control: she watches the
servers, presses the power buttons, carries the cables to the racks,
types at the racks' consoles, works from a cloud for the cloud servers,
and sleeps on the rack when there is nothing to do. She operates
everything; the operator only has to ask.

![Brand board](images/brand-board.png)

![Benihime's scenes: mission control, cables to the racks, a rack's console, on the cloud](images/brand-scenes.png)

All pictures are pixel art, made with [PixelLab](https://pixellab.ai)
from a photo of Benihime. The colors come from that photo: her ginger
coat and cream cheeks, her teal harness and her lime leash.

## Assets

The pictures that components show live in `ui/src/assets/brand/`:
components import them, and the build gives them hashed names that
browsers cache for good. Favicons have fixed addresses and live in
`ui/public/`. All are small PNGs at their native pixel size, with
transparent backgrounds except the portrait and the operator scene.
Paths below are relative to `ui/`; a bare name is in
`src/assets/brand/`.

| File | Size | Where it is used |
|---|---|---|
| `public/favicon-16.png`, `public/favicon-32.png` | 16×16, 32×32 | Browser tabs. Drawn separately for 16 px, not scaled down. |
| `public/favicon.ico` | 16, 32, 64 | The same, as one file for browsers that ask for `/favicon.ico`. |
| `public/apple-touch-icon.png` | 192×192 | Home screens: the logo at 3× on cream. |
| `logo.png` | 64×64 | The mark: the sign-in page, the README, and the top bar on high-density screens. |
| `logo-32.png` | 32×32 | The mark in the top bar on ordinary screens (the same drawing as `favicon-32.png`). |
| `scene-mission.png` | 336×192 | The sign-in page (at 2× on wide screens, 1× on tablets) and the README: Benihime at the central console of the datacenter's mission control. |
| `scene-cables.png` | 336×192 | Docs about provisioning: carrying a coil of network cables down an aisle to an open rack. |
| `scene-terminal.png` | 336×192 | Docs about Hetzner Robot and SSH inspection: typing at a rack's pull-out console. |
| `scene-cloud.png` | 336×192 | Docs about Hetzner Cloud: on a cloud in the sky, typing, with small servers floating on clouds. |
| `operator.png` | 336×192 | The first control-room scene; kept for docs. |
| `state-operating.png` | 128×128 | Connecting to the API: at a console with a headset. |
| `state-provisioning.png` | 128×128 | Hosts on their way (accounts that have not synced yet); later, provisioning: cables to a rack. |
| `state-inspecting.png` | 128×128 | An SSH inspection running, and Hetzner Robot (dedicated servers) in the add-account dialog: at a rack's console. |
| `state-cloud.png` | 128×128 | Hetzner Cloud in the add-account dialog: on a cloud with a laptop. |
| `state-loading.png` | 128×128 | Loading: typing on a laptop. |
| `state-empty.png` | 128×128 | Empty lists ("no hosts yet"): asleep on her cushion next to a server. |
| `state-error.png` | 128×128 | Errors: puzzled, next to a monitor with a warning sign. |
| `state-not-found.png` | 128×128 | No results, page not found: sniffing with a magnifying glass. |
| `mascot-standing.png`, `mascot-sitting.png` | 128×128 | About, docs, release notes. |
| `mascot-portrait.png` | 144×114 | The photo as pixel art: docs and the README only. |
| `icon-hosts.png`, `icon-accounts.png`, `icon-cloud.png` | 32×32 | Page headers and empty states for hosts, accounts and Hetzner Cloud. |

### Using them

- Scale by whole numbers only (1×, 2×, 3×) and turn smoothing off:
  `image-rendering: pixelated`. A pixel picture at 1.5× or smoothed
  looks blurred.
- Do not recolor, crop into the drawing, mirror the logo or add
  outlines and shadows.
- Pixel icons are for brand moments: the logo, page headers, empty and
  error states. Small interface icons (navigation, buttons, table
  actions) stay line icons ([lucide](https://lucide.dev)), which are
  sharp at 16 px on every screen.
- Every picture has alternative text, or `alt=""` when the text next to
  it already says everything. Benihime never carries meaning alone: an
  error state still says what went wrong and what to do.
- Pictures respect `prefers-reduced-motion`: they do not move unless
  motion is allowed, and nothing blinks.

### ISP marks

Where the UI names a provider, a small mark comes before the ISP's
name and product (`Hetzner Robot`): the ISP's initial, `H` for Hetzner,
in a rounded badge drawn with meshi's own tokens (`--c-fg` on
`--c-surface-3`, ringed with `--c-border-strong`), so it works in both
themes.

- Never the ISP's colors, and never a status color: the mark says which
  ISP, not how a host is doing.
- An ISP's logo only where the ISP's terms allow it, and each one is
  recorded in [THIRD_PARTY_NOTICES.md](../THIRD_PARTY_NOTICES.md).
  meshi uses no Hetzner logo or color.
- The text always names the ISP; the mark is decoration and hidden from
  screen readers.
- A new ISP gets an initial or two of its own, different from the
  others, in `ui/src/lib/providers.ts`. A provider type the UI does not
  know shows its type with a server icon in the badge.

## Colors

Two themes, both built from the same palette. The light theme is warm
paper (stone neutrals, ginger accent). The dark theme is the control
room at night: blue-black surfaces, ginger buttons, console-cyan focus
rings.

### Palette

| Name | Hex | Role |
|---|---|---|
| ginger 400 | `#eb9137` | Accent in the dark theme. |
| ginger 500 | `#de8431` | Accent in the light theme (fills only, never text). |
| ginger 600 | `#c76f2a` | Accent hover in the light theme. |
| ginger 700 | `#9a5520` | Accent text and links in the light theme. |
| amber 300 | `#f9b559` | Accent text and hover in the dark theme. |
| cream | `#fce8c7` | Behind the logo, highlights. |
| teal 700 | `#1d5d64` | Benihime's harness; secondary brand color. |
| teal 500 | `#2f8a94` | Focus ring in the light theme. |
| console | `#5fd4d0` | Focus ring in the dark theme. |
| lime | `#a3c64e` | Her leash: occasional highlights, never status. |
| stone 900 | `#1f1b16` | Text in the light theme, text on ginger buttons. |
| night | `#0f1117` | Background in the dark theme. |

### Theme tokens

The UI reads its colors from CSS variables in `ui/src/index.css`;
components use the Tailwind names (`bg-surface`, `text-muted`,
`bg-accent`, …) and never hard-code a color.

| Token | Light | Dark |
|---|---|---|
| `--c-bg` | `#f7f4ef` | `#0f1117` |
| `--c-surface` | `#fffdf9` | `#171a22` |
| `--c-surface-2` | `#f3efe8` | `#1e222c` |
| `--c-surface-3` | `#e7e1d7` | `#2c3240` |
| `--c-border` | `#e7e1d7` | `#262b36` |
| `--c-border-strong` | `#d6cec1` | `#3d4556` |
| `--c-fg` | `#1f1b16` | `#ece9e4` |
| `--c-muted` | `#6b655c` | `#9aa1ad` |
| `--c-subtle` | `#a39e96` | `#5d6678` |
| `--c-accent` | `#de8431` | `#eb9137` |
| `--c-accent-hover` | `#c76f2a` | `#f9b559` |
| `--c-accent-soft` | `#fbeedd` | `#2b2013` |
| `--c-accent-fg` | `#1f1b16` | `#1a1614` |
| `--c-accent-text` | `#9a5520` | `#f9b559` |
| `--c-ring` | `#2f8a94` | `#5fd4d0` |

Text on ginger is dark (`--c-accent-fg`), not white: white on ginger 500
has a contrast of 2.8, dark has 6.1. Contrast ratios (WCAG 2.2):

| Pair | Light | Dark |
|---|---|---|
| text on background | 15.6 | 15.6 |
| muted text on surface | 5.7 | 6.7 |
| muted text on surface 2 | 5.0 | 6.1 |
| button text on accent | 6.1 | 7.4 |
| button text on accent hover | 4.7 | 10.1 |
| accent text on background | 5.2 | 10.6 |
| accent text on accent soft | 5.0 | 8.9 |
| focus ring on background | 3.7 | 10.6 |
| ISP mark (text on surface 3) | 13.2 | 10.6 |

Every text pair meets AA (4.5); the focus ring meets the 3.0 needed for
interface parts. Ginger 500 itself is 2.6 on the light background,
which is why it is never used for text there.

### Status colors

Phases keep their own colors, the same in both themes, from Tailwind's
palette: Available is emerald, Pending sky, Maintenance amber, Held
fuchsia, Claimed violet, Missing rose (`ui/src/lib/status.ts`). A status is always written as well as colored.
Ginger is the brand, not a status: nothing turns orange because it is
in trouble. Nor are providers: the [ISP marks](#isp-marks) stay
neutral.

## Type

- Interface: Inter, with tabular figures in tables
  (`.tabular`).
- Names, IDs, addresses, labels: JetBrains Mono.
- The word mark is "meshi" in lower case, Inter Bold, next to the logo.
  The project is meshi, the provider for clusterctl is `meshi`, and
  CAPSHI is its Cluster API name.

## Voice

Plain and short. Say what happened and what to do next, in that order.
Benihime may appear in empty states and the login page, where nothing
is at stake, and stays out of the way where something is: errors say
what failed, confirmation dialogs say what will happen to which hosts.

| Place | Example |
|---|---|
| Empty hosts list | No hosts yet. Add an ISP account and meshi fetches its servers. |
| Accounts not synced yet | Benihime is bringing the servers in: hosts appear here after the accounts' first sync. |
| Inspection running | Benihime is logged in over SSH, reads the hardware and looks at the disks. This takes up to two minutes. |
| No results | Nothing matches these filters. |
| Not found | This page does not exist. Back to the hosts. |
| Syncing | Fetching servers from robot-main… |
| Error | Could not reach the inventory API (503). Retrying in 10 s. |

## Making new pictures

New pictures are made with PixelLab from the reference photo, with the
same palette as a constraint, so they match the set:

- Benihime: `#1a1614 #3b2a20 #623d1f #9e5822 #c76f2a #de8431 #eb9137
  #f9b559 #fbcd87 #fce8c7 #fffaf0 #1d5d64 #2f8a94 #5fb8bf #a3c64e
  #d6ea7a #e8788f`, with the portrait as the style reference: ginger
  coat, cream cheeks and chest, curled tail, teal harness, happy
  squint.
- Interface icons: `#181714 #363731 #6d6860 #a39e96 #d8d3cb #f7f5f2
  #1d5d64 #2f8a94 #5fb8bf #de8431 #eb9137 #fbcd87 #a3c64e #7bd88f
  #e0524b`, 32×32, transparent, bold outline.
- Control room scenes: `#0f1117 #171a22 #20242f #2c3240 #3d4556
  #5d6678 #8f98a8 #5fd4d0 #2f8a94 #1d5d64 #ffb347 #e0524b #7bd88f
  #a3c64e` plus Benihime's colors. Sky scenes add `#cfe8f0 #9fd0e0
  #6fb4cc #ffffff #e9eef2`.
- Pass two subject references, the photo and `mascot-standing.png`, so
  she stays the same dog. The approved control-room scene as the style
  image pulls new scenes towards its composition; for a new room or the
  sky, leave the style image out and keep the palette.
- Describe what she does, not how she looks, and check every candidate
  against her look: golden-orange coat (not red), cream cheeks, one tail
  curled over her back, the teal harness, the happy squint, four legs.

Sizes are 16, 32, 64, 128 or 336×192, so that every picture scales by
whole numbers. Check a new picture at 1× before adding it.
