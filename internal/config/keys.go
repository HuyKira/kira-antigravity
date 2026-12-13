package config

import (
	"crypto/rand"
	"encoding/binary"
	"sync"
	"sync/atomic"
)

// keyRing holds per-provider rotation state. Round-robin advances a counter;
// random uses crypto/rand so keys are not predictable.
type keyRing struct {
	counter atomic.Uint64
}

var keyRings sync.Map // provider ID -> *keyRing

func ringFor(providerID string) *keyRing {
	if v, ok := keyRings.Load(providerID); ok {
		return v.(*keyRing)
	}
	actual, _ := keyRings.LoadOrStore(providerID, &keyRing{})
	return actual.(*keyRing)
}

// NextKey picks the key a request should use. The zero secret is returned when
// the provider has no usable keys, so callers can treat it as "no auth".
//
// Selection is per-request and independent of stored order, except for
// round-robin, which cycles deterministically starting at the first key.
func (p ProviderConfig) NextKey() SecretString {
	keys := p.EffectiveKeys()
	if len(keys) == 0 {
		return SecretString{}
	}
	if len(keys) == 1 {
		return keys[0].Key
	}
	switch p.RotationMode() {
	case KeyRotationRandom:
		var buf [8]byte
		if _, err := rand.Read(buf[:]); err != nil {
			// Fall back to the counter rather than failing a request.
			n := ringFor(p.ID).counter.Add(1)
			return keys[int(n%uint64(len(keys)))].Key
		}
		return keys[int(binary.BigEndian.Uint64(buf[:])%uint64(len(keys)))].Key
	default: // round-robin
		n := ringFor(p.ID).counter.Add(1) - 1
		return keys[int(n%uint64(len(keys)))].Key
	}
}
