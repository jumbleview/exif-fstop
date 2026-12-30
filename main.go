// Command exif-fstop patches the FNumber (and optionally ApertureValue)
// Exif tag in JPEG or DNG/TIFF files, in place, without touching anything
// else in the file.
package main

import (
	"encoding/binary"
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

func usage() {
	fmt.Fprintf(os.Stderr, `exif-fstop - patch the Exif FNumber tag in JPEG or DNG files

Usage:
  exif-fstop -f <fstop> [-apex] [-n] [-backup] [-insert-missing] file [file ...]

Flags:
`)
	flag.PrintDefaults()
	fmt.Fprintf(os.Stderr, `
<fstop> may be a decimal ("5.6") or an exact fraction ("28/5").

Normally the file is modified in place: the existing FNumber value is an
8-byte RATIONAL already present in the file, so this only overwrites those
8 bytes - nothing else in the file moves or changes size.

If the tag is simply missing (common for manual lenses that don't report
aperture to the camera), -insert-missing will create it - but only in a
JPEG. For DNG/TIFF this always fails instead: that format's metadata sits
right next to the raw image data and other offset-bearing tags, and this
tool does not attempt to insert new tags there.
`)
}

func main() {
	flag.Usage = usage
	fStr := flag.String("f", "", "target f-number, e.g. 5.6 or 28/5 (required)")
	apex := flag.Bool("apex", false, "also update ApertureValue (0x9202) if present, as 2*log2(N)")
	dryRun := flag.Bool("n", false, "dry run: show what would change without writing")
	backup := flag.Bool("backup", false, "copy the original file to <name>.bak before modifying")
	insertMissing := flag.Bool("insert-missing", false, "create the tag if absent (JPEG only; DNG/TIFF always errors instead)")
	flag.Parse()

	files := flag.Args()
	if *fStr == "" || len(files) == 0 {
		usage()
		os.Exit(2)
	}

	newNum, newDen, err := parseRational(*fStr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "exif-fstop: -f %v\n", err)
		os.Exit(2)
	}

	var apexNum, apexDen uint32
	if *apex {
		apexNum, apexDen, err = apexFromFNumber(newNum, newDen)
		if err != nil {
			fmt.Fprintf(os.Stderr, "exif-fstop: -apex: %v\n", err)
			os.Exit(2)
		}
	}

	exitCode := 0
	for _, path := range files {
		if err := processFile(path, newNum, newDen, *apex, apexNum, apexDen, *dryRun, *backup, *insertMissing); err != nil {
			fmt.Fprintf(os.Stderr, "exif-fstop: %s: %v\n", path, err)
			exitCode = 1
		}
	}
	os.Exit(exitCode)
}

func processFile(path string, newNum, newDen uint32, doApex bool, apexNum, apexDen uint32, dryRun, backup, insertMissing bool) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}

	isJPEG, base, jpegSeg, err := detectFormat(data)
	if err != nil {
		return err
	}
	header, err := parseTIFFHeader(data, base)
	if err != nil {
		return err
	}
	exifIFDAbs, err := locateExifIFD(data, header)
	if err != nil {
		return err
	}

	fn, err := locateExifRationalTag(data, header, exifIFDAbs, tagFNumber)
	if err != nil {
		return err
	}
	var av tagPatch
	if doApex {
		av, err = locateExifRationalTag(data, header, exifIFDAbs, tagApertureValue)
		if err != nil {
			return err
		}
	}

	var toInsert []newTagSpec
	if !fn.present {
		switch {
		case !isJPEG:
			return fmt.Errorf("no FNumber tag (0x829D) found in Exif IFD; inserting new tags isn't supported for DNG/TIFF")
		case !insertMissing:
			return fmt.Errorf("no FNumber tag (0x829D) found in Exif IFD; pass -insert-missing to create it (JPEG only)")
		default:
			toInsert = append(toInsert, newTagSpec{tag: tagFNumber, num: newNum, den: newDen})
		}
	}
	if doApex && !av.present && isJPEG && insertMissing {
		toInsert = append(toInsert, newTagSpec{tag: tagApertureValue, num: apexNum, den: apexDen})
	}

	if fn.present {
		fmt.Printf("%s: FNumber %s -> %s\n", path, formatRational(fn.oldNum, fn.oldDen), formatRational(newNum, newDen))
	} else {
		fmt.Printf("%s: FNumber not present -> will create it as %s\n", path, formatRational(newNum, newDen))
	}
	if doApex {
		switch {
		case av.present:
			fmt.Printf("%s: ApertureValue %s -> %s\n", path, formatRational(av.oldNum, av.oldDen), formatRational(apexNum, apexDen))
		case isJPEG && insertMissing:
			fmt.Printf("%s: ApertureValue not present -> will create it as %s\n", path, formatRational(apexNum, apexDen))
		default:
			fmt.Printf("%s: ApertureValue tag not present, skipping\n", path)
		}
	}

	if dryRun {
		return nil
	}

	if len(toInsert) > 0 {
		entryCount := int(header.bo.Uint16(data[exifIFDAbs : exifIFDAbs+2]))
		insertPosAbs := exifIFDAbs + 2 + entryCount*12
		data, err = insertMissingExifTags(data, header, exifIFDAbs, insertPosAbs, jpegSeg.payloadEnd, toInsert)
		if err != nil {
			return fmt.Errorf("inserting missing tag(s): %w", err)
		}
		growth := len(toInsert) * 20 // 12 bytes of entry + 8 bytes of value, per tag
		// The JPEG segment-length field is always big-endian, regardless of
		// the embedded TIFF's own byte order (header.bo). Its position is
		// before insertPosAbs, so it hasn't moved; it still holds the OLD
		// value since insertMissingExifTags never touches it.
		newPayloadLen := int(binary.BigEndian.Uint16(data[jpegSeg.lengthFieldAt:jpegSeg.lengthFieldAt+2])) + growth
		if newPayloadLen > 0xFFFF {
			return fmt.Errorf("inserting missing tag(s) would grow the APP1 segment past 65535 bytes")
		}
		binary.BigEndian.PutUint16(data[jpegSeg.lengthFieldAt:jpegSeg.lengthFieldAt+2], uint16(newPayloadLen))

		// Positions may have shifted; re-locate before patching.
		exifIFDAbs, err = locateExifIFD(data, header)
		if err != nil {
			return fmt.Errorf("re-locating Exif IFD after insert: %w", err)
		}
		fn, err = locateExifRationalTag(data, header, exifIFDAbs, tagFNumber)
		if err != nil || !fn.present {
			return fmt.Errorf("re-locating FNumber after insert: %w", err)
		}
		if doApex {
			av, err = locateExifRationalTag(data, header, exifIFDAbs, tagApertureValue)
			if err != nil {
				return fmt.Errorf("re-locating ApertureValue after insert: %w", err)
			}
		}
	}

	if err := writeRational(data, header.bo, fn.absPos, fn.signed, newNum, newDen); err != nil {
		return fmt.Errorf("FNumber: %w", err)
	}
	if doApex && av.present {
		if err := writeRational(data, header.bo, av.absPos, av.signed, apexNum, apexDen); err != nil {
			return fmt.Errorf("ApertureValue: %w", err)
		}
	}

	if backup {
		if err := os.WriteFile(path+".bak", mustReadOriginal(path), 0o644); err != nil {
			return fmt.Errorf("writing backup: %w", err)
		}
	}

	return writeFileAtomic(path, data)
}

// mustReadOriginal re-reads the file from disk so the backup is the
// untouched original, not the in-memory patched copy.
func mustReadOriginal(path string) []byte {
	b, err := os.ReadFile(path)
	if err != nil {
		// Extremely unlikely (we just read it successfully moments ago);
		// surface as an empty backup rather than panicking mid-write.
		return nil
	}
	return b
}

// detectFormat sniffs the file format and returns the absolute offset
// where the embedded TIFF structure begins. For a JPEG it also returns the
// located APP1/Exif segment, needed if a missing tag has to be inserted.
func detectFormat(data []byte) (isJPEG bool, base int, seg *jpegExifSegment, err error) {
	if len(data) >= 2 && data[0] == 0xFF && data[1] == 0xD8 {
		seg, err := findJPEGExifSegment(data)
		if err != nil {
			return false, 0, nil, err
		}
		return true, seg.tiffBase, seg, nil
	}
	if len(data) >= 4 && ((data[0] == 'I' && data[1] == 'I') || (data[0] == 'M' && data[1] == 'M')) {
		return false, 0, nil, nil
	}
	return false, 0, nil, fmt.Errorf("unrecognized file format (not JPEG or TIFF/DNG)")
}

// writeFileAtomic writes data to a temp file in the same directory as path,
// then renames it over path, so a crash mid-write never leaves a half
// written file in place.
func writeFileAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".exif-fstop-*.tmp")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	defer os.Remove(tmpPath) // no-op once the rename below succeeds

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}

	info, err := os.Stat(path)
	if err == nil {
		os.Chmod(tmpPath, info.Mode())
	}

	return os.Rename(tmpPath, path)
}
