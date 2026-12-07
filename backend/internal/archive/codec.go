// Package archive stores messages in compressed segments.
//
// A segment holds the messages of one chat. It is one S3 object: a 12-byte
// header and one zstd frame (with checksum) of a serialized
// wabkp.archive.v1.Segment. A per-account dictionary helps small segments.
//
// The package has the segment codec, the dictionary trainer, the sealer (moves
// staged rows into segments), the compactor (merges small segments), the
// orphan sweep and the reader (staged rows and segments in one order).
package archive

import (
	"encoding/binary"
	"errors"
	"fmt"
	"runtime/debug"
	"sync"
	"sync/atomic"
	"time"

	"github.com/klauspost/compress/zstd"
	"google.golang.org/protobuf/proto"

	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
)

// File header layout (all numbers little endian):
//
//	0..3  magic "WSEG"
//	4     version (1)
//	5     flags
//	6..7  reserved (0)
//	8..11 dictionary ID (0 if flag FlagDict is not set)
const (
	headerSize = 12
	version    = 1

	// FlagDict is set if the zstd frame uses a dictionary.
	FlagDict = 1 << 0
	// FlagEncrypted is reserved for encryption at rest. It is not used yet.
	FlagEncrypted = 1 << 1

	// encoderWindow is the zstd window of the encoder. A segment has at most
	// 4 MiB of records, so a bigger window only costs memory.
	encoderWindow = 4 << 20
	// encoderIdleTTL is the time after which unused encoders are released.
	// An encoder of a high level holds about 20 MiB.
	encoderIdleTTL = 30 * time.Second

	// maxDecodedSize bounds the decoded size of one segment. A segment has at
	// most 4 MiB of records, but a single record can be bigger.
	maxDecodedSize = 256 << 20
)

var magic = [4]byte{'W', 'S', 'E', 'G'}

// Errors of the codec. Use errors.Is.
var (
	ErrBadMagic    = errors.New("archive: bad segment magic")
	ErrBadVersion  = errors.New("archive: unsupported segment version")
	ErrTruncated   = errors.New("archive: truncated segment")
	ErrUnknownDict = errors.New("archive: unknown dictionary")
	ErrEncrypted   = errors.New("archive: encrypted segments are not supported")
	ErrCorrupt     = errors.New("archive: corrupt segment")
)

// Header is the parsed file header.
type Header struct {
	Version uint8
	Flags   uint8
	DictID  uint32
}

// ParseHeader reads the header of a segment file.
func ParseHeader(blob []byte) (Header, error) {
	if len(blob) < headerSize {
		return Header{}, ErrTruncated
	}
	if [4]byte(blob[:4]) != magic {
		return Header{}, ErrBadMagic
	}
	h := Header{Version: blob[4], Flags: blob[5], DictID: binary.LittleEndian.Uint32(blob[8:12])}
	if h.Version != version {
		return Header{}, fmt.Errorf("%w: %d", ErrBadVersion, h.Version)
	}
	if h.Flags&FlagEncrypted != 0 {
		return Header{}, ErrEncrypted
	}
	if h.Flags&FlagDict == 0 && h.DictID != 0 {
		return Header{}, fmt.Errorf("%w: dictionary ID without flag", ErrCorrupt)
	}
	return h, nil
}

// zstdDictMagic starts every zstd dictionary. The zstd dictionary ID follows.
const zstdDictMagic = 0xEC30A437

type dictInfo struct {
	data []byte
	// zstdID is the ID inside the dictionary. The zstd frame carries it.
	zstdID uint32
}

// Codec encodes and decodes segment files. It is safe for concurrent use.
// The decoder is shared between calls. Encoders are created when needed (one
// per call; one idle encoder is kept for the next call) and the idle one is
// closed after encoderIdleTTL, so an idle server does not hold their memory.
type Codec struct {
	mu      sync.Mutex // guards dicts, spare, inUse, idle and decoder rebuilds
	dicts   map[uint32]dictInfo
	spare   *pooledEncoder // the idle encoder, if any
	inUse   int
	idle    *time.Timer
	idleTTL time.Duration
	dec     atomic.Pointer[decoderSet]
	level   zstd.EncoderLevel
}

type decoderSet struct {
	dec   *zstd.Decoder
	dicts map[uint32]dictInfo
}

// DefaultLevel is the compression level of segments. SpeedBetterCompression
// gives a ratio within 2 % of the best level with much less memory and time.
const DefaultLevel = zstd.SpeedBetterCompression

// NewCodec returns a codec with no dictionaries. Segments are compressed with
// DefaultLevel.
func NewCodec() (*Codec, error) { return NewCodecLevel(DefaultLevel) }

// NewCodecLevel is NewCodec with another compression level (benchmarks).
func NewCodecLevel(level zstd.EncoderLevel) (*Codec, error) {
	c := &Codec{dicts: map[uint32]dictInfo{}, level: level, idleTTL: encoderIdleTTL}
	set, err := newDecoderSet(nil)
	if err != nil {
		return nil, err
	}
	c.dec.Store(set)
	return c, nil
}

func newDecoderSet(dicts map[uint32]dictInfo) (*decoderSet, error) {
	opts := []zstd.DOption{zstd.WithDecoderMaxMemory(maxDecodedSize), zstd.WithDecoderConcurrency(4)}
	if len(dicts) > 0 {
		list := make([][]byte, 0, len(dicts))
		for _, d := range dicts {
			list = append(list, d.data)
		}
		opts = append(opts, zstd.WithDecoderDicts(list...))
	}
	dec, err := zstd.NewReader(nil, opts...)
	if err != nil {
		return nil, fmt.Errorf("zstd decoder: %w", err)
	}
	return &decoderSet{dec: dec, dicts: dicts}, nil
}

func parseDict(data []byte) (dictInfo, error) {
	if len(data) < 8 || binary.LittleEndian.Uint32(data[:4]) != zstdDictMagic {
		return dictInfo{}, errors.New("archive: not a zstd dictionary")
	}
	return dictInfo{data: data, zstdID: binary.LittleEndian.Uint32(data[4:8])}, nil
}

// HasDict tells if the dictionary is registered.
func (c *Codec) HasDict(id uint32) bool {
	_, ok := c.dec.Load().dicts[id]
	return ok
}

// AddDict registers a dictionary under an ID (the ID in the segment header,
// not zero). Adding the same ID with the same data again does nothing.
func (c *Codec) AddDict(id uint32, data []byte) error {
	if id == 0 {
		return errors.New("archive: dictionary ID 0 is reserved")
	}
	info, err := parseDict(data)
	if err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if old, ok := c.dicts[id]; ok {
		if string(old.data) == string(data) {
			return nil
		}
		return fmt.Errorf("archive: dictionary %d is registered with other data", id)
	}
	next := make(map[uint32]dictInfo, len(c.dicts)+1)
	for k, v := range c.dicts {
		next[k] = v
	}
	next[id] = info
	set, err := newDecoderSet(next)
	if err != nil {
		return err
	}
	c.dicts = next
	c.dec.Store(set)
	return nil
}

// pooledEncoder is an encoder with the dictionary it was made for.
type pooledEncoder struct {
	id  uint32
	enc *zstd.Encoder
}

// acquire returns an encoder for a dictionary ID (0 is no dictionary). Call
// release when the encoding is done. At most one idle encoder is kept: a
// dictionary encoder holds tens of MiB, so one per account would add up.
func (c *Codec) acquire(dictID uint32) (*pooledEncoder, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.spare
	if p != nil && p.id == dictID {
		c.spare = nil
	} else {
		opts := []zstd.EOption{
			zstd.WithEncoderLevel(c.level), zstd.WithEncoderCRC(true),
			zstd.WithEncoderConcurrency(1), zstd.WithWindowSize(encoderWindow),
		}
		if dictID != 0 {
			d, ok := c.dicts[dictID]
			if !ok {
				return nil, fmt.Errorf("%w: %d", ErrUnknownDict, dictID)
			}
			opts = append(opts, zstd.WithEncoderDict(d.data))
		}
		enc, err := zstd.NewWriter(nil, opts...)
		if err != nil {
			return nil, fmt.Errorf("zstd encoder: %w", err)
		}
		p = &pooledEncoder{id: dictID, enc: enc}
	}
	c.inUse++
	if c.idle != nil {
		c.idle.Stop()
	}
	return p, nil
}

// release gives the encoder back. It becomes the spare one (the older spare
// is closed).
func (c *Codec) release(p *pooledEncoder) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.inUse--
	if old := c.spare; old != nil {
		_ = old.enc.Close()
	}
	c.spare = p
	if c.inUse == 0 {
		c.idle = time.AfterFunc(c.idleTTL, c.releaseIdle)
	}
}

// releaseIdle closes the spare encoder if nobody uses the codec.
func (c *Codec) releaseIdle() {
	c.mu.Lock()
	if c.inUse > 0 || c.spare == nil {
		c.mu.Unlock()
		return
	}
	_ = c.spare.enc.Close()
	c.spare = nil
	c.mu.Unlock()
	// Give the memory back to the system now.
	debug.FreeOSMemory()
}

// Close releases the encoder and the decoder. The codec must not be used after.
func (c *Codec) Close() {
	c.mu.Lock()
	if c.idle != nil {
		c.idle.Stop()
	}
	if c.spare != nil {
		_ = c.spare.enc.Close()
		c.spare = nil
	}
	c.mu.Unlock()
	c.dec.Load().dec.Close()
}

// Encode makes a segment file from a serialized archive.v1.Segment. dictID 0
// means no dictionary, else the dictionary must be registered.
func (c *Codec) Encode(dictID uint32, segment []byte) ([]byte, error) {
	p, err := c.acquire(dictID)
	if err != nil {
		return nil, err
	}
	defer c.release(p)
	enc := p.enc
	out := make([]byte, headerSize, headerSize+len(segment)/3+64)
	copy(out, magic[:])
	out[4] = version
	if dictID != 0 {
		out[5] = FlagDict
		binary.LittleEndian.PutUint32(out[8:12], dictID)
	}
	return enc.EncodeAll(segment, out), nil
}

// EncodeSegment serializes and encodes a segment.
func (c *Codec) EncodeSegment(dictID uint32, seg *archivev1.Segment) ([]byte, error) {
	raw, err := proto.Marshal(seg)
	if err != nil {
		return nil, fmt.Errorf("marshal segment: %w", err)
	}
	return c.Encode(dictID, raw)
}

// Decode checks and decompresses a segment file. It returns the serialized
// archive.v1.Segment. It fails on a bad header, an unknown dictionary and on
// damaged data (the zstd checksum).
func (c *Codec) Decode(blob []byte) ([]byte, error) {
	h, err := ParseHeader(blob)
	if err != nil {
		return nil, err
	}
	set := c.dec.Load()
	frame := blob[headerSize:]
	var fh zstd.Header
	if err := fh.Decode(frame); err != nil {
		return nil, fmt.Errorf("%w: frame header: %w", ErrCorrupt, err)
	}
	if h.Flags&FlagDict != 0 {
		d, ok := set.dicts[h.DictID]
		if !ok {
			return nil, fmt.Errorf("%w: %d", ErrUnknownDict, h.DictID)
		}
		if fh.DictionaryID != d.zstdID {
			return nil, fmt.Errorf("%w: dictionary %d does not match the frame", ErrCorrupt, h.DictID)
		}
	} else if fh.DictionaryID != 0 {
		return nil, fmt.Errorf("%w: frame needs a dictionary but the header has none", ErrCorrupt)
	}
	// Small payloads (under about 300 bytes) have no content size in the frame.
	// The decoder limits the output size (WithDecoderMaxMemory) in this case too.
	if fh.HasFCS && fh.FrameContentSize > maxDecodedSize {
		return nil, fmt.Errorf("%w: bad content size", ErrCorrupt)
	}
	var hint []byte
	if fh.HasFCS {
		hint = make([]byte, 0, fh.FrameContentSize)
	}
	out, err := set.dec.DecodeAll(frame, hint)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCorrupt, err)
	}
	return out, nil
}

// DecodeSegment decodes a segment file into messages.
func (c *Codec) DecodeSegment(blob []byte) (*archivev1.Segment, error) {
	raw, err := c.Decode(blob)
	if err != nil {
		return nil, err
	}
	seg := &archivev1.Segment{}
	if err := proto.Unmarshal(raw, seg); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrCorrupt, err)
	}
	return seg, nil
}
