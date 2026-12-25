package service

import (
	"encoding/json"
	"testing"

	cmap "github.com/orcaman/concurrent-map/v2"
)

// 每个实例的标识都不同：收到自己发的广播时忽略，收到其他实例发的则失效本地缓存。
func TestInvalidatePubSubHandleMessage(t *testing.T) {
	s := &WorkflowService{
		invokeRootChainMapCache: cmap.New[*invokeCacheEntry](),
		invokeCacheGen:          map[string]uint64{},
		chainPoolVersions:       cmap.New[*chainPoolEntry](),
	}
	self, peer := newInvalidatePubSub(s), newInvalidatePubSub(s)
	key := cacheKeyOf("p", "key")
	for _, c := range []struct {
		name, sender string
		wantCached   bool
	}{
		{"自己发的", self.selfID, true},
		{"其他实例发的", peer.selfID, false},
	} {
		s.invokeRootChainMapCache.Set(key, &invokeCacheEntry{Version: "1"})
		b, err := json.Marshal(rootChainInvalidateEvent{Project: "p", ChainKey: "key", Reason: reasonSetCurrent, SenderID: c.sender})
		if err != nil {
			t.Fatal(err)
		}
		self.handleMessage(string(b))
		if s.invokeRootChainMapCache.Has(key) != c.wantCached {
			t.Errorf("%s：缓存是否保留应为 %v", c.name, c.wantCached)
		}
	}
}
