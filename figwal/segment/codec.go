package segment

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"strconv"
)

var (
	ErrCorrupt     = errors.New("corrupt entry")
	ErrNotJSON     = errors.New("payload is not valid JSON")
	ErrNotObject   = errors.New("payload must be a JSON object")
	ErrReservedKey = errors.New("payload uses reserved sidecar key (_idx, _hash or _span)")
	ErrEmptyFrame  = errors.New("binary codec: an empty payload frames as zeros, which a torn tail also reads as")
)

type CorruptFrameError struct {
	Offset int64
}

func (e *CorruptFrameError) Error() string {
	return fmt.Sprintf("corrupt frame at byte %d with valid frames after it", e.Offset)
}

func (e *CorruptFrameError) Unwrap() error { return ErrCorrupt }

type SegmentCodec interface {
	Frame(idx uint64, payload []byte) ([]byte, error)

	ReadFrame(r io.ReaderAt, off, nextOff int64) (payload []byte, frameLen int, err error)

	ScanFrames(r io.Reader, fn func(off int64, frameLen int) error) error

	Hash(payload []byte) (string, error)

	FileExt() string
	Name() string
}

type RunCodec interface {
	SegmentCodec
	FrameRun(last, span uint64, payload []byte) ([]byte, error)
	ScanRuns(r io.Reader, fn func(off int64, frameLen int, last, span uint64) error) error
}

const headerSize = 8

type BinaryCodec struct{}

func (BinaryCodec) Name() string    { return "binary" }
func (BinaryCodec) FileExt() string { return ".seg" }

func (BinaryCodec) Hash(payload []byte) (string, error) {
	return fmt.Sprintf("%08x", crc32.ChecksumIEEE(payload)), nil
}

func (BinaryCodec) Frame(_ uint64, payload []byte) ([]byte, error) {
	if len(payload) == 0 {
		return nil, ErrEmptyFrame
	}
	buf := make([]byte, headerSize+len(payload))
	binary.LittleEndian.PutUint32(buf[0:4], uint32(len(payload)))
	binary.LittleEndian.PutUint32(buf[4:8], crc32.ChecksumIEEE(payload))
	copy(buf[headerSize:], payload)
	return buf, nil
}

func (BinaryCodec) ReadFrame(r io.ReaderAt, off, nextOff int64) ([]byte, int, error) {
	if nextOff > off {
		length := int(nextOff - off)
		if length < headerSize {
			return nil, 0, ErrCorrupt
		}
		buf := make([]byte, length)
		if _, err := r.ReadAt(buf, off); err != nil {
			return nil, 0, err
		}
		n := binary.LittleEndian.Uint32(buf[0:4])
		if int(n)+headerSize != length {
			return nil, 0, ErrCorrupt
		}
		return buf[headerSize:], length, nil
	}
	var hdr [headerSize]byte
	if _, err := r.ReadAt(hdr[:], off); err != nil {
		return nil, 0, err
	}
	n := binary.LittleEndian.Uint32(hdr[0:4])
	payload := make([]byte, n)
	if n > 0 {
		if _, err := r.ReadAt(payload, off+headerSize); err != nil {
			return nil, 0, err
		}
	}
	return payload, headerSize + int(n), nil
}

func (BinaryCodec) ScanFrames(r io.Reader, fn func(off int64, frameLen int) error) error {
	off := int64(0)
	for {
		var hdr [headerSize]byte
		_, err := io.ReadFull(r, hdr[:])
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return nil
		}
		if err != nil {
			return err
		}
		n := binary.LittleEndian.Uint32(hdr[0:4])
		h := crc32.NewIEEE()
		if _, err := io.CopyN(h, r, int64(n)); err == io.EOF {
			return nil
		} else if err != nil {
			return err
		}
		sum := binary.LittleEndian.Uint32(hdr[4:8])
		if n == 0 || h.Sum32() != sum {
			if binaryFrameFollows(r) {
				return &CorruptFrameError{Offset: off}
			}
			return nil
		}
		frameLen := headerSize + int(n)
		if err := fn(off, frameLen); err != nil {
			return err
		}
		off += int64(frameLen)
	}
}

func binaryFrameFollows(r io.Reader) bool {
	for {
		var hdr [headerSize]byte
		if _, err := io.ReadFull(r, hdr[:]); err != nil {
			return false
		}
		n := int64(binary.LittleEndian.Uint32(hdr[0:4]))
		h := crc32.NewIEEE()
		if copied, err := io.CopyN(h, r, n); err != nil || copied != n {
			return false
		}
		if n > 0 && h.Sum32() == binary.LittleEndian.Uint32(hdr[4:8]) {
			return true
		}
	}
}

type JSONLCodec struct{}

func (JSONLCodec) Name() string    { return "jsonl" }
func (JSONLCodec) FileExt() string { return ".jsonl" }

func (JSONLCodec) Hash(payload []byte) (string, error) {
	return ValueHash(payload)
}

const (
	sidecarIdx  = "_idx"
	sidecarHash = "_hash"
	sidecarSpan = "_span"
)

func (c JSONLCodec) Frame(idx uint64, payload []byte) ([]byte, error) {
	return c.FrameRun(idx, 1, payload)
}

func (JSONLCodec) FrameRun(idx, span uint64, payload []byte) ([]byte, error) {
	obj, err := decodeJSONObject(payload)
	if err != nil {
		return nil, err
	}
	if _, exists := obj[sidecarIdx]; exists {
		return nil, ErrReservedKey
	}
	if _, exists := obj[sidecarHash]; exists {
		return nil, ErrReservedKey
	}
	if _, exists := obj[sidecarSpan]; exists && idx > 0 {
		return nil, ErrReservedKey
	}
	if span == 0 || span > 1 && span > idx {
		return nil, fmt.Errorf("%w: a record at %d cannot stand for %d", ErrCorrupt, idx, span)
	}
	if span > 1 {
		obj[sidecarSpan] = span
	}
	canon, err := marshalCanonical(obj)
	if err != nil {
		return nil, err
	}
	obj[sidecarIdx] = idx
	obj[sidecarHash] = hashCanonical(canon)
	line, err := marshalCanonical(obj)
	if err != nil {
		return nil, err
	}
	return append(line, '\n'), nil
}

func (JSONLCodec) VerifiesOnRead() bool { return true }

func (JSONLCodec) ReadFrame(r io.ReaderAt, off, nextOff int64) ([]byte, int, error) {
	if nextOff <= off {
		return nil, 0, errors.New("jsonl ReadFrame requires nextOff > off")
	}
	length := int(nextOff - off)
	buf := make([]byte, length)
	if _, err := r.ReadAt(buf, off); err != nil {
		return nil, 0, err
	}
	line, err := decodeJSONLLine(buf, true)
	if err != nil {
		return nil, 0, err
	}
	return line.payload, length, nil
}

func decodeJSONObject(b []byte) (map[string]any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, ErrNotJSON
	}
	obj, ok := v.(map[string]any)
	if !ok {
		return nil, ErrNotObject
	}
	return obj, nil
}

func (c JSONLCodec) ScanFrames(r io.Reader, fn func(off int64, frameLen int) error) error {
	return c.ScanRuns(r, func(off int64, frameLen int, _, _ uint64) error { return fn(off, frameLen) })
}

func (JSONLCodec) ScanRuns(r io.Reader, fn func(off int64, frameLen int, last, span uint64) error) error {
	reader, ok := r.(*bufio.Reader)
	if !ok {
		reader = bufio.NewReaderSize(r, 64<<10)
	}
	off := int64(0)
	var line []byte
	for {
		part, err := reader.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			line = append(line, part...)
			continue
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		frame := part
		if len(line) > 0 {
			line = append(line, part...)
			frame = line
		}
		decoded, err := decodeJSONLLine(frame, true)
		if err != nil {
			if jsonlLineFollows(reader) {
				return &CorruptFrameError{Offset: off}
			}
			return nil
		}
		frameLen := len(frame)
		if err := fn(off, frameLen, decoded.last, decoded.span); err != nil {
			return err
		}
		off += int64(frameLen)
		line = line[:0]
	}
}

func jsonlLineFollows(reader *bufio.Reader) bool {
	var line []byte
	for {
		part, err := reader.ReadSlice('\n')
		if errors.Is(err, bufio.ErrBufferFull) {
			line = append(line, part...)
			continue
		}
		if err != nil {
			return false
		}
		frame := part
		if len(line) > 0 {
			frame = append(line, part...)
		}
		if _, derr := decodeJSONLLine(append([]byte(nil), frame...), true); derr == nil {
			return true
		}
		line = line[:0]
	}
}

type jsonlLine struct {
	payload    []byte
	last, span uint64
}

func decodeJSONLLine(line []byte, verify bool) (jsonlLine, error) {
	if n := len(line); n > 0 && line[n-1] == '\n' {
		line = line[:n-1]
	}
	var stored string
	if verify && len(line) >= len(hashPrefix)+hashHexLen && bytes.HasPrefix(line, []byte(hashPrefix)) {
		stored = string(line[len(hashPrefix) : len(hashPrefix)+hashHexLen])
	}
	if payload, last, ok := fastDecodeCanonicalLine(line); ok {
		if verify && hashCanonical(payload) != stored {
			return jsonlLine{}, ErrCorrupt
		}
		return splitSpan(payload, last)
	}
	return slowDecodeJSONLLine(line, verify)
}

const (
	hashPrefix = `{"_hash":"`
	idxPrefix  = `","_idx":`
	spanPrefix = `{"_span":`
)

func digits(b []byte) (n uint64, width int) {
	for width < len(b) && b[width] >= '0' && b[width] <= '9' {
		n = n*10 + uint64(b[width]-'0')
		width++
	}
	return n, width
}

func splitSpan(payload []byte, last uint64) (jsonlLine, error) {
	whole := jsonlLine{payload: payload, last: last, span: 1}
	if last == 0 || !bytes.HasPrefix(payload, []byte(spanPrefix)) {
		return whole, nil
	}
	span, width := digits(payload[len(spanPrefix):])
	at := len(spanPrefix) + width
	if span < 2 || span > last || at >= len(payload) {
		return jsonlLine{}, ErrCorrupt
	}
	switch payload[at] {
	case ',':
		payload[at] = '{'
		return jsonlLine{payload: payload[at:], last: last, span: span}, nil
	case '}':
		return jsonlLine{payload: []byte("{}"), last: last, span: span}, nil
	}
	return jsonlLine{}, ErrCorrupt
}

func fastDecodeCanonicalLine(line []byte) (payload []byte, last uint64, ok bool) {
	min := len(hashPrefix) + hashHexLen + len(idxPrefix) + 1 + 1
	if len(line) < min {
		return nil, 0, false
	}
	if !bytes.HasPrefix(line, []byte(hashPrefix)) {
		return nil, 0, false
	}
	p := len(hashPrefix) + hashHexLen
	if !bytes.HasPrefix(line[p:], []byte(idxPrefix)) {
		return nil, 0, false
	}
	p += len(idxPrefix)
	last, width := digits(line[p:])
	if width == 0 {
		return nil, 0, false
	}
	p += width
	if p >= len(line) || line[len(line)-1] != '}' {
		return nil, 0, false
	}
	switch line[p] {
	case '}':
		if p != len(line)-1 {
			return nil, 0, false
		}
		return []byte{'{', '}'}, last, true
	case ',':
		line[p] = '{'
		return line[p:], last, true
	default:
		return nil, 0, false
	}
}

func slowDecodeJSONLLine(line []byte, verify bool) (jsonlLine, error) {
	obj, err := decodeJSONObject(line)
	if err != nil {
		return jsonlLine{}, ErrCorrupt
	}
	storedHash, ok := obj[sidecarHash].(string)
	if !ok {
		return jsonlLine{}, ErrCorrupt
	}
	idx, ok := obj[sidecarIdx]
	if !ok {
		return jsonlLine{}, ErrCorrupt
	}
	last, _ := sidecarNumber(idx)
	delete(obj, sidecarHash)
	delete(obj, sidecarIdx)
	payload, err := marshalCanonical(obj)
	if err != nil {
		return jsonlLine{}, ErrCorrupt
	}
	if verify && hashCanonical(payload) != storedHash {
		return jsonlLine{}, ErrCorrupt
	}
	raw, spans := obj[sidecarSpan]
	if last == 0 || !spans {
		return jsonlLine{payload: payload, last: last, span: 1}, nil
	}
	span, ok := sidecarNumber(raw)
	if !ok || span < 2 || span > last {
		return jsonlLine{}, ErrCorrupt
	}
	delete(obj, sidecarSpan)
	if payload, err = marshalCanonical(obj); err != nil {
		return jsonlLine{}, ErrCorrupt
	}
	return jsonlLine{payload: payload, last: last, span: span}, nil
}

func sidecarNumber(v any) (uint64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	u, err := strconv.ParseUint(n.String(), 10, 64)
	return u, err == nil
}
