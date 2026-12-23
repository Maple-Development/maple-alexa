package peerjs

import "errors"

const (
	chunkSize   = 16_384
	sendWindow  = 262_144
	ackEvery    = 65_536
	maxPart     = 16_300
	maxParts    = 12 << 20 / maxPart
	maxPartials = 4
)

type partial struct {
	parts [][]byte
	count int
}

type assembler struct {
	waiting map[float64]*partial
}

func (a *assembler) add(data []byte) (map[string]any, bool, error) {
	value, err := unpack(data)
	if err != nil {
		return nil, false, err
	}
	message, ok := value.(map[string]any)
	if !ok {
		return nil, false, errors.New("message is not an object")
	}
	switch marker := message["__peerData"].(type) {
	case nil:
		return message, false, nil
	case float64:
		whole, err := a.join(marker, message)
		if err != nil || whole == nil {
			return nil, false, err
		}
		return a.add(whole)
	default:
		return nil, true, nil
	}
}

func (a *assembler) join(id float64, message map[string]any) ([]byte, error) {
	index, okIndex := message["n"].(float64)
	total, okTotal := message["total"].(float64)
	data, okData := message["data"].([]byte)
	if !okIndex || !okTotal || !okData || total < 1 || total > maxParts || index < 0 || index >= total || len(data) > maxPart {
		return nil, errors.New("message part is invalid")
	}
	if a.waiting == nil {
		a.waiting = map[float64]*partial{}
	}
	parts := a.waiting[id]
	if parts == nil {
		if len(a.waiting) >= maxPartials {
			return nil, errors.New("too many unfinished messages")
		}
		parts = &partial{parts: make([][]byte, int(total))}
		a.waiting[id] = parts
	}
	at := int(index)
	if len(parts.parts) != int(total) || parts.parts[at] != nil {
		return nil, errors.New("message part doesn't fit")
	}
	parts.parts[at] = append([]byte{}, data...)
	if parts.count++; parts.count < len(parts.parts) {
		return nil, nil
	}
	delete(a.waiting, id)
	var whole []byte
	for _, part := range parts.parts {
		whole = append(whole, part...)
	}
	return whole, nil
}
