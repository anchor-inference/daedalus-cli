package remote

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"
	"time"
)

// firstPort and ports are where the desktop app's server listens: on the first that was free.
const (
	firstPort = 8765
	ports     = 11
)

// Discover finds a Daedalus on this machine. It asks only this machine, and only for the one word that
// the server gives to anybody.
func Discover(ctx context.Context) []string {
	ctx, cancel := context.WithTimeout(ctx, 600*time.Millisecond)
	defer cancel()
	found := make([]string, ports)
	var all sync.WaitGroup
	for i := range ports {
		all.Go(func() {
			if base := fmt.Sprintf("http://127.0.0.1:%d", firstPort+i); answers(ctx, base) {
				found[i] = base
			}
		})
	}
	all.Wait()
	return slices.DeleteFunc(found, func(s string) bool { return s == "" })
}

func answers(ctx context.Context, base string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/cli/hello", nil)
	if err != nil {
		return false
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var hello struct {
		Service  string `json:"service"`
		Contract int    `json:"contract"`
	}
	return resp.StatusCode == http.StatusOK && json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&hello) == nil &&
		hello.Service == "daedalus" && hello.Contract >= 2
}
