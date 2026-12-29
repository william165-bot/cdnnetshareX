package webrtc

import (
	"encoding/binary"

	"github.com/pion/stun/v2"
)

// iceAttrControlling builds an ICE-CONTROLLING (0x802A) attribute with the
// given tiebreaker value (a 64-bit unsigned integer, per RFC 8445 §5.2).
type iceAttrControlling uint64

func (c iceAttrControlling) AddTo(m *stun.Message) error {
	v := make([]byte, 8)
	binary.BigEndian.PutUint64(v, uint64(c))
	m.Add(stun.AttrICEControlling, v)
	return nil
}

// iceAttrControlled builds an ICE-CONTROLLED (0x8029) attribute.
type iceAttrControlled uint64

func (c iceAttrControlled) AddTo(m *stun.Message) error {
	v := make([]byte, 8)
	binary.BigEndian.PutUint64(v, uint64(c))
	m.Add(stun.AttrICEControlled, v)
	return nil
}

// iceAttrPriority builds a PRIORITY (0x0024) attribute, 4-byte unsigned int.
type iceAttrPriority uint32

func (p iceAttrPriority) AddTo(m *stun.Message) error {
	v := make([]byte, 4)
	binary.BigEndian.PutUint32(v, uint32(p))
	m.Add(stun.AttrPriority, v)
	return nil
}
