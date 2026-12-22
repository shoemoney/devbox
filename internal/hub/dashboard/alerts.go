package dashboard

import "net/http"

// GET /api/alerts (any viewer) ->
// {enabled,webhooks,current:[Incident],recent:[Incident]}. Incident =
// {id,kind,device,device_name,share,subpath,message,since,resolved_at,muted,
// notified}; kind is offline|mount|disk|hub-disk, times are Unix ms,
// resolved_at is 0 while current. recent is newest first, at most 50.
// Webhook URLs are never included.

// SetAlerts supplies the /api/alerts body. Safe on a nil Dashboard.
func (d *Dashboard) SetAlerts(snapshot func() any) {
	if d != nil {
		d.alerts.Store(&snapshot)
	}
}

func (d *Dashboard) alertRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/alerts", func(w http.ResponseWriter, _ *http.Request) {
		if f := d.alerts.Load(); f != nil {
			writeLiveJSON(w, (*f)())
			return
		}
		writeLiveJSON(w, map[string]any{"enabled": false, "webhooks": 0, "current": []any{}, "recent": []any{}})
	})
}
