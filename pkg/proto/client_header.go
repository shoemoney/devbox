package proto

// ClientHeader carries "<version> <os>/<arch>" on device requests, so the hub
// can show what each box runs. Optional: older clients do not send it.
const ClientHeader = "X-Devbox-Client"
