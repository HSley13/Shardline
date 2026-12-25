// Package dashboard serves the coordinator's web interface.
package dashboard

import (
	"net/http"

	"google.golang.org/protobuf/encoding/protojson"

	"github.com/HSley13/shardline/internal/pb"
)

// Source provides cluster snapshots.
type Source interface {
	State() *pb.ClusterState
}

var jsonOpts = protojson.MarshalOptions{EmitUnpopulated: true}

func Handler(src Source) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		b, err := jsonOpts.Marshal(src.State())
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Cache-Control", "no-store")
		w.Write(b)
	})
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write([]byte(placeholder))
	})
	return mux
}

// placeholder stands in until the live dashboard page lands (README §6).
const placeholder = `<!doctype html><meta charset="utf-8"><title>Shardline</title>
<style>body{font:14px system-ui;margin:2rem;background:#fff;color:#111}@media(prefers-color-scheme:dark){body{background:#111;color:#eee}}pre{white-space:pre-wrap}</style>
<h1>Shardline</h1><p>Live cluster state (refreshes every second):</p><pre id="s">loading…</pre>
<script>
async function tick(){try{const r=await fetch('/api/state');document.getElementById('s').textContent=JSON.stringify(await r.json(),null,2)}catch(e){document.getElementById('s').textContent='coordinator unreachable'}}
tick();setInterval(tick,1000)
</script>`
