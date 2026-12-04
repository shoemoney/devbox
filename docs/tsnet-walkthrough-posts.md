# Short post

My devbox hub embeds Tailscale via tsnet. Here is the setup, three sharp edges, and a recorded local sync and MCP demo. Clients use regular Tailscale. https://github.com/shoemoney/devbox/blob/main/docs/tsnet-walkthrough.md

# Forum or Reddit post

I built devbox to sync working directories through a self-hosted hub, and embedded Tailscale's tsnet so the hub can join a tailnet without a separate daemon or router port forwarding. This walkthrough covers hub setup, two clients using regular Tailscale, MCP tools for coding agents, and three implementation lessons: https://github.com/shoemoney/devbox/blob/main/docs/tsnet-walkthrough.md. The recording shows actual loopback sync and MCP discovery on one computer; real-tailnet enrollment was not exercised for this walkthrough.
