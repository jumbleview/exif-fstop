# exif-fstop
CLI utility to set/change f-stop value in the image file

 (Anthropic Claude did most of the coding upon my request.)
 
The goal is to set f-stop value in image files produced by digital cameras with vintage manual focus lenses which does not have the way to convey t-stop value to het camera.

Usage:
  exif-fstop -f <fstop> [-apex] [-n] [-backup] [-insert-missing] file [file ...]

Flags:
  -apex
    	also update ApertureValue (0x9202) if present, as 2*log2(N)
  -backup
    	copy the original file to <name>.bak before modifying
  -f string
    	target f-number, e.g. 5.6 or 28/5 (required)
  -insert-missing
    	create the tag if absent (JPEG only; DNG/TIFF always errors instead)
  -n	dry run: show what would change without writing

<fstop> may be a decimal ("5.6") or an exact fraction ("28/5").

Normally the file is modified in place: the existing FNumber value is an
8-byte RATIONAL already present in the file, so this only overwrites those
8 bytes - nothing else in the file moves or changes size.

If the tag is simply missing (common for manual lenses that don't report
aperture to the camera), -insert-missing will create it - but only in a
JPEG. For DNG/TIFF this always fails instead: that format's metadata sits
right next to the raw image data and other offset-bearing tags, and this
tool does not attempt to insert new tags there.
