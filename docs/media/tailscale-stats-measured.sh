# Prints the recorded measurements from tailscale-resource-samples.json (sourced by the VHS tape).
measured() {
  jq -r '.summary.busy6 as $b | .summary.idle as $i |
  "HUB  AWS t4g.small, 2 vCPU, 1.8 GiB, \(.hub.version)",
  "  \($b.hub.rss_mb_median) MiB RSS while 6 boxes sync",
  "  \($b.hub.cpu_pct_one_core_avg)% of one vCPU avg, p95 \($b.hub.cpu_pct_one_core_p95)%",
  "  idle: \($i.hub.rss_mb_median) MiB, \($i.hub.cpu_pct_one_core_avg)% CPU",
  "  \($b.hub.traffic_in_window.transfer_events) transfers, \($b.hub.traffic_in_window.mb_total) MB in \($b.hub.seconds|floor) s",
  "BOX         RSS MiB   % of one vCPU",
  ($b.clients | to_entries[] | "\(.key|.+"          "|.[0:10])  \(.value.rss_mb_median|tostring|.+"      "|.[0:6])    \(.value.cpu_pct_one_core_avg)")' tailscale-resource-samples.json
}
