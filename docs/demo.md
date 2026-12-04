# 🎬 devbox in 1 · 2 · 3

<p align="center"><img src="media/hero-live.gif" alt="Live dashboard on a phone" width="300"></p>

🎥 **Watch it:** [a 96-second real run](media/demo-123-cloud.mp4) against a cloud hub, recorded at phone size: two fresh machines paste the line, a share is made and given from the dashboard, files land and an edit flows back. The join key is blurred.

Paste one line per computer, then do everything else from the dashboard on your phone.
No config files, no SSH, no port forwarding.

## 1️⃣ Start the hub (once, on any always-on machine)

```bash
curl -fsSL https://git.shoemoney.ai/shoemoney/devbox-dist/releases/download/latest/install.sh -o install.sh
sh install.sh --hub --no-service
devbox-hub serve --data ~/hub-data --tailscale --tailscale-hostname devbox-hub \
  --dashboard --dashboard-tailscale --dashboard-admin-user you@example.com
```

- Open the Tailscale login link it prints, once. The node identity stays in `~/hub-data/tailscale`.
- It prints the dashboard address: `https://devbox-hub.<your-tailnet>.ts.net`. Open it on your phone.
- Anyone on your tailnet can watch. Only the logins you name with `--dashboard-admin-user` can change things.

## 2️⃣ Add your computers (one pasted line each)

<p align="center"><img src="media/add-a-box.gif" alt="Adding a box: tap Add a box, copy the line (join key blurred), the box appears live" width="300"></p>

1. On the **Boxes** page, tap the glowing **Add a box** (the big ＋).
2. Pick the hub address (the recommended one is selected) and tap **Continue**. If the hub offers shares, **Share this box gets when it joins (optional)** is there too; **Decide later in the dashboard** is the recommended choice. Pick the computer's system (Linux, macOS, Windows; yours is preselected) and tap **Make my one-time command**.
3. Tap **Copy the command**, paste the line into a terminal on that computer, and press Enter.

That line installs devbox if needed, joins with a one-time key that expires in 10 minutes, and
installs a small background service that starts at login. The computer pops onto the live map
within a second or two: the screen says **Joined**, and turns to **is syncing** the moment its first file moves. The recommended next step is **Give it a share**. Do the same on every computer you want in.

> No user service manager (some containers, WSL without systemd)? The line stops after joining
> and tells you to run `devbox start`.

## 3️⃣ Share a folder and watch it sync

<p align="center"><img src="media/new-share.gif" alt="New share from laptop ~/projects/myapp, give it to desktop, watch it sync" width="300"></p>

1. Tap **Shares**, then **New share**, then **From a folder on a box**.
2. **Box that has the folder:** type `lap` and pick *laptop*. **Folder on that box:** `~/projects/myapp` (suggestions appear as you type). The share name fills itself in (*myapp*). Tap **Create myapp**.
3. Tap **Give it to other boxes** (or **Give to boxes** on the share's card). Nothing is ticked for you unless only one other box exists: tick *desktop*, choose **Read & write** or **Read only**, then tap **Give myapp to 1 box**.
4. Watch the row go *Pending → Syncing*. The files land in `~/devbox/myapp` on the desktop.
   Edit a file on either computer and it shows up on the other a moment later, live on the map.

Change your mind? Open the share (**Details**): switch a box between **Read & write** and **Read only**, or tap **Remove**. The confirm names the box and says it keeps its files; **Keep it** is preselected.

<p align="center"><img src="media/read-only-remove.gif" alt="Switching a box to read only, then removing the share; its files stay" width="300"></p>

The rules for what you can and can't do:
- `.devignore` files work like `.gitignore`, in any folder ([recording](../README.md#-nested-devignore)). Ignored files such as `build/` and `node_modules/` stay put.
- **Read only** boxes get every change but cannot push their own.
- Removing a share from a box stops syncing and **keeps every file** on that box.
- Each box can only see the shares it was given.
- Two computers on the same network? Turn on `[lan] enabled = true` and they swap chunks with each other directly, instead of downloading everything from the hub.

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
| 1 | Phone, Live tab | Hold for 3 s on the live map | "This is my devbox hub. It runs in the cloud on my tailnet, so I can watch it from anywhere, even my phone." |
| 2 | Phone | Tap **Add a box**, **Continue**, pick Linux, **Make my one-time command**, **Copy the command** | "Adding a computer is one line, with the join key already in it, like joining a swarm." |
| 3 | Desktop terminal | Paste, Enter | "Paste it on the new machine…" |
| 4 | Phone | The desktop appears on the map | "…and there it is. Joined, and running in the background." |
| 5 | Phone | **Shares → New share → From a folder on a box**, type `lap`, pick laptop, folder `~/projects/myapp`, **Create myapp** | "Now I'll share my project folder straight from the laptop." |
| 6 | Phone | **Give it to other boxes** → tick desktop → **Read & write** → **Give myapp to 1 box** | "And give it to the desktop. No commands on the desktop at all." |
| 7 | Desktop terminal | `ls ~/devbox/myapp` (`build/` is absent) | "The files are already there, but not the build folder: `.devignore` works just like `.gitignore`." |
| 8 | Desktop | `echo 'print("hi from desktop")' >> ~/devbox/myapp/src/app.py` | "Edit on the desktop…" |
| 9 | Laptop + phone | `cat ~/projects/myapp/src/app.py` while a transfer flies across the map | "…and it's on the laptop a moment later. You can watch every byte move." |
| 10 | Phone | Switch to **Log**, tap the search field (*Search files, or pick a box, share or type*), type `app.py` | "Every transfer is logged and searchable." |
| 11 | Phone or laptop | **Present** (wide screens) | "devbox: your working tree, everywhere." |

**Retakes:** if a box shows *error*, tap it. The card says what happened and which fix is recommended.
After a retake, clean up from the dashboard: open the share, **Remove** it from the desktop (its files stay), then delete the box on the **Boxes** page.
