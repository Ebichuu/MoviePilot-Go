package notification

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/moviepilot-go/moviepilot-go/internal/notificationconfig"
)

func TestTelegramSenderAndRegistryUseProxy(t *testing.T) {
	t.Parallel()

	var proxyHits atomic.Int32
	proxySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxyHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer proxySrv.Close()

	reg := NewRegistry(nil)
	if err := reg.Replace(notificationconfig.Snapshot{
		Telegrams: []notificationconfig.Telegram{{
			Name:     "TG",
			BotToken: "111:TOKEN",
			ChatID:   "222",
			APIURL:   "http://telegram-unreachable.invalid",
			Switchs:  []string{string(TypeManual)},
		}},
	}); err != nil {
		t.Fatalf("Replace: %v", err)
	}
	// Live proxy update rebuilds senders with the configured proxy.
	if err := reg.SetProxy(proxySrv.URL); err != nil {
		t.Fatalf("SetProxy: %v", err)
	}
	if err := reg.Send(context.Background(), Message{
		Type:  TypeManual,
		Title: "Proxy Test",
		Text:  "Routed via HTTP proxy",
	}); err != nil {
		t.Fatalf("Send via proxy failed: %v", err)
	}
	if proxyHits.Load() != 1 {
		t.Fatalf("proxyHits = %d, want 1", proxyHits.Load())
	}
}
