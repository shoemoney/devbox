# 🎬 devbox in 1 · 2 · 3

<p align="center"><img src="media/hero-live.gif" alt="Green-on-black Live dashboard on a phone, with a neon sun above a two-column grid of connected boxes" width="300"></p>

🎥 **Watch it:** [a 96-second cloud-hub recording](media/demo-123-cloud.mp4) shows two fresh machines joining, a share going to a second box, and an edit syncing back. The recording predates v2.6.0 and blurs the join key.

Paste one line per computer, then do everything else from the dashboard on your phone.
The phone and computers need to reach the hub over Tailscale. This walkthrough uses the default devbox settings.

## 1️⃣ Start the hub (once, on any always-on machine)

```bash
curl -fsSL https://git.shoemoney.ai/shoemoney/devbox-dist/releases/download/latest/install.sh -o install.sh
sh install.sh --hub --no-service --bin-dir "$HOME/.local/bin"
"$HOME/.local/bin/devbox-hub" serve --data ~/hub-data --tailscale --tailscale-hostname devbox-hub \
  --dashboard --dashboard-tailscale --dashboard-admin-user you@example.com
```

- Open the Tailscale login link it prints, once. The node identity stays in `~/hub-data/tailscale`.
- Open the dashboard address it prints on your phone. It uses HTTPS when a Tailscale certificate is available and falls back to tailnet HTTP on port 8099.
- Tailnet policy controls who can view the dashboard. Replace `you@example.com` with the Tailscale login that will administer it in this walkthrough.

## 2️⃣ Add your computers (one pasted line each)

<p align="center"><img src="media/tailscale-add-a-box.gif" alt="Split screen showing the dashboard's one-time command copied on a phone and pasted in a terminal, followed by the new box appearing on the Live map" width="480"></p>

The recording uses a brand-new user account on a Linux PC on the tailnet. The pasted line installs devbox, joins, and starts the background service; the first file arrives 1.59 s after Enter. The setup clicks before Copy play at 5× speed.

1. On the **Boxes** page, tap the glowing **Add a box** (the big ＋).
2. Pick the hub address. If the hub offers shares, leave **Share this box gets when it joins (optional)** on **Decide later in the dashboard**. Tap **Continue**, choose the new computer’s operating system, and tap **Make my one-time command**.
3. Tap **Copy the command** (if the browser blocks the clipboard, for example over the tailnet HTTP fallback, tap **I’ll copy it by hand** and select the line), paste the line into a terminal on that computer (PowerShell on Windows), and press Enter.

That line installs devbox if needed, joins with a one-time key that expires in 10 minutes, and
tries to install a background service that starts at login. The wizard shows **Joined** when
the computer joins the hub. Choose **Give it a share** to start setup. The status changes to **Syncing** once a transfer starts. Repeat for each computer.

> No user service manager (some containers, WSL without systemd)? The line stops after joining
> and tells you to run `devbox start`.

## 3️⃣ Share a folder and watch it sync

<p align="center"><img src="media/new-share.gif" alt="New share from laptop ~/projects/myapp, give it to desktop, watch it sync" width="300"></p>

1. Tap **Shares**, then **New share**, then **From a folder on a box**.
2. **Box that has the folder:** type `lap` and pick *laptop*. **Folder on that box:** `~/projects/myapp` (suggestions appear as you type). The share name fills itself in (*myapp*). Tap **Create myapp**.
3. When the laptop shows **Syncing**, tap **Give it to other boxes**, or open **Details** on the share and tap **Give to boxes**. Select *desktop* if needed. The dashboard preselects it when it is the only eligible box. Leave **Read & write** selected for this demo, then tap **Give myapp to 1 box**.
4. Watch the row go *Pending → Syncing*. The files land in `~/devbox/myapp` on the desktop.
   Edit a file on either computer and it shows up on the other a moment later, live on the map.

Change your mind? Open the share (**Details**): switch a box between **Read & write** and **Read only**, or tap **Remove**. The confirm names the box and says it keeps its files; **Keep it** is preselected.

<p align="center"><img src="media/read-only-remove.gif" alt="Switching a box to read only, then removing the share; its files stay" width="300"></p>

The rules for what you can and can't do:
- `.devignore` files work like `.gitignore`, in any folder ([recording](../README.md#-nested-devignore)). Ignored files such as `build/` and `node_modules/` stay put.
- **Read only** boxes get every change but cannot push their own.
- Removing a share from a box stops syncing and **keeps every file** on that box.
- Each box can only see the shares it was given.
- For two computers on the same network, set `enabled = true` under `[lan]` in each box’s `config.toml`. They can fetch chunks directly from one another and fall back to the hub when needed.

Lost? Tap **Show me how** on any page for a guided walkthrough.

---

## 🎥 Filming script (about 3 minutes)

**Setup before rolling**

| Item | State |
|---|---|
| Hub | Running on the tailnet |
| Phone | Dashboard open on the **Live** tab |
| Laptop | `~/projects/myapp` holds a small app with `src/`, `README.md`, a `build/` folder and a `.devignore` containing `build/` |
| Desktop | Terminal open; devbox not installed (a fresh home directory is fine) |
| Screen recording | Phone screen and the desktop terminal, side by side |

| # | Shot | Do | Say |
|---|---|---|---|
| 1 | Phone, Live tab | Hold for 3 s on the neon sun, grid horizon, digital rain and connected boxes | "This is my devbox hub. It runs in the cloud on my tailnet, so I can watch it from anywhere, even my phone." |
| 2 | Phone | Tap **Add a box**, **Continue**, pick Linux, **Make my one-time command**, **Copy the command** | "Adding a computer is one line, with the join key already in it, like joining a swarm." |
| 3 | Desktop terminal | Paste, Enter | "Paste it on the new machine…" |
| 4 | Phone | Hold for **Joined**, then open **Live** once the service connects | "…and there it is. Joined, and running in the background." |
| 5 | Phone | **Shares → New share → From a folder on a box**, type `lap`, pick laptop, folder `~/projects/myapp`, **Create myapp** | "Now I'll share my project folder straight from the laptop." |
| 6 | Phone | Wait for **Syncing** on the laptop, then **Give it to other boxes** → select desktop → **Read & write** → **Give myapp to 1 box** | "And give it to the desktop. No commands on the desktop at all." |
| 7 | Desktop terminal | `ls ~/devbox/myapp` (`build/` is absent) | "The files are already there, but not the build folder: `.devignore` works just like `.gitignore`." |
| 8 | Desktop | `echo 'print("hi from desktop")' >> ~/devbox/myapp/src/app.py` | "Edit on the desktop…" |
| 9 | Laptop + phone | `cat ~/projects/myapp/src/app.py` while a transfer flies across the map | "…and it's on the laptop a moment later. You can see the transfer on Live." |
| 10 | Phone | Switch to **Log**, tap the search field (*Search files, boxes, shares*), type `app.py` | "Search the transfer log by file name." |
| 11 | 1920×1080 display | On **Live**, turn on **Present** if needed | "devbox: your working tree, everywhere." |

**Retakes:** if a box shows *error*, tap it. The card says what happened and which fix is recommended.
After a retake, clean up from the dashboard: open the share, **Remove** it from the desktop (its files stay), then delete the box on the **Boxes** page.
