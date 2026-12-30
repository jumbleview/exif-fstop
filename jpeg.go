package main

import (
	"encoding/binary"
	"fmt"
)

const exifHeader = "Exif\x00\x00"

// jpegExifSegment locates the APP1/Exif segment within a JPEG.
type jpegExifSegment struct {
	lengthFieldAt int // absolute offset of the segment's 2-byte length field
	tiffBase      int // absolute offset where the embedded TIFF structure begins
	payloadEnd    int // absolute offset one past the end of this segment's payload
}

// findJPEGExifSegment walks a JPEG's marker segments looking for the APP1
// segment carrying "Exif\0\0".
func findJPEGExifSegment(data []byte) (*jpegExifSegment, error) {
	if len(data) < 4 || data[0] != 0xFF || data[1] != 0xD8 {
		return nil, fmt.Errorf("not a JPEG file")
	}
	pos := 2
	for pos+4 <= len(data) {
		if data[pos] != 0xFF {
			return nil, fmt.Errorf("malformed JPEG: expected marker at offset %d", pos)
		}
		marker := data[pos+1]
		pos += 2

		// Markers with no payload (standalone).
		if marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7) {
			continue
		}
		if marker == 0xD9 { // EOI
			break
		}
		if marker == 0xDA { // SOS: entropy-coded data follows, Exif APP1 always precedes this
			break
		}
		if pos+2 > len(data) {
			return nil, fmt.Errorf("malformed JPEG: truncated segment length at offset %d", pos)
		}
		lengthFieldAt := pos
		segLen := int(binary.BigEndian.Uint16(data[pos : pos+2]))
		if segLen < 2 {
			return nil, fmt.Errorf("malformed JPEG: bad segment length at offset %d", pos)
		}
		payloadStart := pos + 2
		payloadEnd := pos + segLen
		if payloadEnd > len(data) {
			return nil, fmt.Errorf("malformed JPEG: segment at offset %d runs past end of file", pos)
		}
		if marker == 0xE1 && payloadEnd-payloadStart >= len(exifHeader) &&
			string(data[payloadStart:payloadStart+len(exifHeader)]) == exifHeader {
			return &jpegExifSegment{
				lengthFieldAt: lengthFieldAt,
				tiffBase:      payloadStart + len(exifHeader),
				payloadEnd:    payloadEnd,
			}, nil
		}
		pos = payloadEnd
	}
	return nil, fmt.Errorf("no Exif (APP1) segment found in JPEG")
}

// findJPEGTIFFBase is a convenience wrapper for callers that only need the
// embedded TIFF structure's start offset.
func findJPEGTIFFBase(data []byte) (int, error) {
	seg, err := findJPEGExifSegment(data)
	if err != nil {
		return 0, err
	}
	return seg.tiffBase, nil
}
