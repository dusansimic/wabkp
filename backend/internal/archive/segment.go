package archive

import (
	"slices"
	"strings"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	archivev1 "github.com/dusansimic/wabkp/backend/gen/wabkp/archive/v1"
)

// Limits of one segment.
const (
	MaxSegmentMessages = 5000
	MaxSegmentRawBytes = 4 << 20
)

// segmentBuilder makes the serialized archive.v1.Segment from serialized
// ArchivedMessage records without parsing them: a segment is a list of
// length-delimited records in field 1.
type segmentBuilder struct {
	buf   []byte
	count int
}

func (b *segmentBuilder) add(record []byte) {
	b.buf = protowire.AppendTag(b.buf, 1, protowire.BytesType)
	b.buf = protowire.AppendBytes(b.buf, record)
	b.count++
}

// marshalSegment serializes messages into a segment in the given order.
func marshalSegment(msgs []*archivev1.ArchivedMessage) ([]byte, error) {
	var b segmentBuilder
	for _, m := range msgs {
		rec, err := proto.Marshal(m)
		if err != nil {
			return nil, err
		}
		b.add(rec)
	}
	return b.buf, nil
}

// compareMessages orders messages by (ts, wa_id).
func compareMessages(a, b *archivev1.ArchivedMessage) int {
	if a.GetTsMs() != b.GetTsMs() {
		if a.GetTsMs() < b.GetTsMs() {
			return -1
		}
		return 1
	}
	return strings.Compare(a.GetWaId(), b.GetWaId())
}

func sortMessages(msgs []*archivev1.ArchivedMessage) {
	slices.SortStableFunc(msgs, compareMessages)
}
