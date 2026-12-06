package store

import (
	"slices"

	"github.com/jack-work/figaro/api/rpc"
)

var storeRepairs = []string{"grants-moved", "quota-mirror"}

func Fingerprint() rpc.StoreFingerprint {
	channels := make(map[string]int, len(channelSchemas))
	for key, s := range channelSchemas {
		channels[key] = s.version
	}
	return rpc.StoreFingerprint{
		Generation: storeVersion,
		Channels:   channels,
		Repairs:    slices.Sorted(slices.Values(storeRepairs)),
	}
}
