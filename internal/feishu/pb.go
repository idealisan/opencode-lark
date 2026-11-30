package feishu

import (
	"encoding/binary"
	"errors"
)

// Minimal protobuf wire codec for the pbbp2.Frame used by Feishu WebSocket.

type PBHeader struct {
	Key   string
	Value string
}

type Frame struct {
	SeqID           uint64
	LogID           uint64
	Service         int32
	Method          int32
	Headers         []PBHeader
	PayloadEncoding string
	PayloadType     string
	Payload         []byte
	LogIDNew        string
}

func appendVarint(dst []byte, v uint64) []byte {
	var buf [10]byte
	n := binary.PutUvarint(buf[:], v)
	return append(dst, buf[:n]...)
}

func appendTag(dst []byte, field int, wire int) []byte {
	return appendVarint(dst, uint64(field<<3|wire))
}

func appendBytes(dst []byte, field int, data []byte) []byte {
	dst = appendTag(dst, field, 2)
	dst = appendVarint(dst, uint64(len(data)))
	return append(dst, data...)
}

func appendString(dst []byte, field int, s string) []byte {
	return appendBytes(dst, field, []byte(s))
}

func appendVarintField(dst []byte, field int, v uint64) []byte {
	dst = appendTag(dst, field, 0)
	return appendVarint(dst, v)
}

func encodeHeader(h PBHeader) []byte {
	var b []byte
	b = appendString(b, 1, h.Key)
	b = appendString(b, 2, h.Value)
	return b
}

// Marshal encodes a Frame using protobuf field numbers 1..9.
func (f Frame) Marshal() []byte {
	var b []byte
	// Fields 1–4 are proto2 `required` in pbbp2.Frame: they must always be
	// encoded, even when zero. Omitting SeqID/LogID/Method would make the
	// server reject ping and event-ack frames.
	b = appendVarintField(b, 1, f.SeqID)
	b = appendVarintField(b, 2, f.LogID)
	b = appendVarintField(b, 3, uint64(int64(f.Service)))
	b = appendVarintField(b, 4, uint64(int64(f.Method)))
	for _, h := range f.Headers {
		b = appendBytes(b, 5, encodeHeader(h))
	}
	if f.PayloadEncoding != "" {
		b = appendString(b, 6, f.PayloadEncoding)
	}
	if f.PayloadType != "" {
		b = appendString(b, 7, f.PayloadType)
	}
	if len(f.Payload) > 0 {
		b = appendBytes(b, 8, f.Payload)
	}
	if f.LogIDNew != "" {
		b = appendString(b, 9, f.LogIDNew)
	}
	return b
}

type pbReader struct {
	b   []byte
	pos int
}

func (r *pbReader) varint() (uint64, error) {
	v, n := binary.Uvarint(r.b[r.pos:])
	if n <= 0 {
		return 0, errors.New("bad varint")
	}
	r.pos += n
	return v, nil
}

func (r *pbReader) bytes() ([]byte, error) {
	n, err := r.varint()
	if err != nil {
		return nil, err
	}
	if int(n) > len(r.b)-r.pos {
		return nil, errors.New("short bytes")
	}
	out := r.b[r.pos : r.pos+int(n)]
	r.pos += int(n)
	return out, nil
}

func parseHeader(data []byte) (PBHeader, error) {
	r := &pbReader{b: data}
	var h PBHeader
	for r.pos < len(r.b) {
		tag, err := r.varint()
		if err != nil {
			return h, err
		}
		field, wire := int(tag>>3), int(tag&7)
		switch {
		case field == 1 && wire == 2:
			v, err := r.bytes()
			if err != nil {
				return h, err
			}
			h.Key = string(v)
		case field == 2 && wire == 2:
			v, err := r.bytes()
			if err != nil {
				return h, err
			}
			h.Value = string(v)
		default:
			if err := skipField(r, wire); err != nil {
				return h, err
			}
		}
	}
	return h, nil
}

func skipField(r *pbReader, wire int) error {
	switch wire {
	case 0:
		_, err := r.varint()
		return err
	case 1:
		if r.pos+8 > len(r.b) {
			return errors.New("short fixed64")
		}
		r.pos += 8
	case 2:
		_, err := r.bytes()
		return err
	case 5:
		if r.pos+4 > len(r.b) {
			return errors.New("short fixed32")
		}
		r.pos += 4
	default:
		return errors.New("unsupported wire type")
	}
	return nil
}

// Unmarshal decodes a pbbp2.Frame.
func UnmarshalFrame(data []byte) (Frame, error) {
	r := &pbReader{b: data}
	var f Frame
	for r.pos < len(r.b) {
		tag, err := r.varint()
		if err != nil {
			return f, err
		}
		field, wire := int(tag>>3), int(tag&7)
		switch {
		case field == 1 && wire == 0:
			f.SeqID, _ = r.varint()
		case field == 2 && wire == 0:
			f.LogID, _ = r.varint()
		case field == 3 && wire == 0:
			v, _ := r.varint()
			f.Service = int32(v)
		case field == 4 && wire == 0:
			v, _ := r.varint()
			f.Method = int32(v)
		case field == 5 && wire == 2:
			v, err := r.bytes()
			if err != nil {
				return f, err
			}
			h, err := parseHeader(v)
			if err != nil {
				return f, err
			}
			f.Headers = append(f.Headers, h)
		case field == 6 && wire == 2:
			v, _ := r.bytes()
			f.PayloadEncoding = string(v)
		case field == 7 && wire == 2:
			v, _ := r.bytes()
			f.PayloadType = string(v)
		case field == 8 && wire == 2:
			v, _ := r.bytes()
			f.Payload = append([]byte(nil), v...)
		case field == 9 && wire == 2:
			v, _ := r.bytes()
			f.LogIDNew = string(v)
		default:
			if err := skipField(r, wire); err != nil {
				return f, err
			}
		}
	}
	return f, nil
}

func headerValue(headers []PBHeader, key string) string {
	for _, h := range headers {
		if h.Key == key {
			return h.Value
		}
	}
	return ""
}
