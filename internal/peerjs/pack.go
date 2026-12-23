package peerjs

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

const maxDepth = 16

var errShort = errors.New("message is cut off")

type unpacker struct {
	data  []byte
	depth int
}

func unpack(data []byte) (any, error) {
	u := unpacker{data: data}
	return u.value()
}

func (u *unpacker) take(size int) ([]byte, error) {
	if size < 0 || size > len(u.data) {
		return nil, errShort
	}
	taken := u.data[:size]
	u.data = u.data[size:]
	return taken, nil
}

func (u *unpacker) number(size int) (uint64, error) {
	taken, err := u.take(size)
	if err != nil {
		return 0, err
	}
	var wide [8]byte
	copy(wide[8-size:], taken)
	return binary.BigEndian.Uint64(wide[:]), nil
}

func (u *unpacker) value() (any, error) {
	first, err := u.take(1)
	if err != nil {
		return nil, err
	}
	kind := first[0]
	switch {
	case kind < 0x80:
		return float64(kind), nil
	case kind >= 0xe0:
		return float64(int8(kind)), nil
	case kind < 0x90:
		return u.object(int(kind & 0x0f))
	case kind < 0xa0:
		return u.array(int(kind & 0x0f))
	case kind < 0xb0:
		return u.take(int(kind & 0x0f))
	case kind < 0xc0:
		return u.text(int(kind & 0x0f))
	}
	switch kind {
	case 0xc0, 0xc1:
		return nil, nil
	case 0xc2, 0xc3:
		return kind == 0xc3, nil
	case 0xca:
		bits, err := u.number(4)
		return float64(math.Float32frombits(uint32(bits))), err
	case 0xcb:
		bits, err := u.number(8)
		return math.Float64frombits(bits), err
	case 0xcc, 0xcd, 0xce, 0xcf:
		number, err := u.number(1 << (kind - 0xcc))
		return float64(number), err
	case 0xd0:
		number, err := u.number(1)
		return float64(int8(number)), err
	case 0xd1:
		number, err := u.number(2)
		return float64(int16(number)), err
	case 0xd2:
		number, err := u.number(4)
		return float64(int32(number)), err
	case 0xd3:
		number, err := u.number(8)
		return float64(int64(number)), err
	case 0xd8, 0xd9:
		return sized(u, kind == 0xd9, u.text)
	case 0xda, 0xdb:
		return sized(u, kind == 0xdb, u.take)
	case 0xdc, 0xdd:
		return sized(u, kind == 0xdd, u.array)
	case 0xde, 0xdf:
		return sized(u, kind == 0xdf, u.object)
	}
	return nil, fmt.Errorf("unknown type %#x", kind)
}

func sized[T any](u *unpacker, long bool, read func(int) (T, error)) (any, error) {
	width := 2
	if long {
		width = 4
	}
	size, err := u.number(width)
	if err != nil {
		return nil, err
	}
	return read(int(size))
}

func (u *unpacker) text(size int) (string, error) {
	taken, err := u.take(size)
	return string(taken), err
}

func (u *unpacker) nested(size int, each func() error) error {
	if size > len(u.data) {
		return errShort
	}
	if u.depth++; u.depth > maxDepth {
		return errors.New("message is nested too deeply")
	}
	defer func() { u.depth-- }()
	for range size {
		if err := each(); err != nil {
			return err
		}
	}
	return nil
}

func (u *unpacker) array(size int) ([]any, error) {
	var list []any
	err := u.nested(size, func() error {
		item, err := u.value()
		list = append(list, item)
		return err
	})
	return list, err
}

func (u *unpacker) object(size int) (map[string]any, error) {
	object := map[string]any{}
	err := u.nested(size, func() error {
		key, err := u.value()
		if err != nil {
			return err
		}
		item, err := u.value()
		object[fmt.Sprint(key)] = item
		return err
	})
	return object, err
}

func packAck(offset int64) []byte {
	message := []byte{0x82}
	message = appendText(message, "type")
	message = appendText(message, "ack")
	message = appendText(message, "nextOffset")
	switch {
	case offset <= 0x7f:
		return append(message, byte(offset))
	case offset <= math.MaxUint32:
		return binary.BigEndian.AppendUint32(append(message, 0xce), uint32(offset))
	default:
		return binary.BigEndian.AppendUint64(append(message, 0xcf), uint64(offset))
	}
}

func appendText(message []byte, text string) []byte {
	return append(append(message, 0xb0|byte(len(text))), text...)
}
