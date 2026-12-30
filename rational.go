package main

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// gcd returns the greatest common divisor of a and b (both non-negative).
func gcd(a, b uint64) uint64 {
	for b != 0 {
		a, b = b, a%b
	}
	if a == 0 {
		return 1
	}
	return a
}

// reduceRational divides num and den by their gcd.
func reduceRational(num, den uint64) (uint64, uint64) {
	if den == 0 {
		return num, den
	}
	g := gcd(num, den)
	return num / g, den / g
}

// parseRational parses a user-supplied f-number argument into a reduced
// num/den pair. Accepts either a decimal ("5.6") or an exact fraction
// ("28/5"). Decimal input is converted exactly (no float rounding) by
// working from the decimal digits directly.
func parseRational(s string) (num, den uint32, err error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, 0, fmt.Errorf("empty value")
	}

	if strings.Contains(s, "/") {
		parts := strings.SplitN(s, "/", 2)
		n, err1 := strconv.ParseUint(strings.TrimSpace(parts[0]), 10, 32)
		d, err2 := strconv.ParseUint(strings.TrimSpace(parts[1]), 10, 32)
		if err1 != nil || err2 != nil || d == 0 {
			return 0, 0, fmt.Errorf("invalid fraction %q", s)
		}
		rn, rd := reduceRational(n, d)
		if rn > math.MaxUint32 || rd > math.MaxUint32 {
			return 0, 0, fmt.Errorf("fraction %q out of range", s)
		}
		return uint32(rn), uint32(rd), nil
	}

	neg := strings.HasPrefix(s, "-")
	if neg {
		return 0, 0, fmt.Errorf("f-number must be positive: %q", s)
	}

	intPart, fracPart, hasDot := strings.Cut(s, ".")
	if !hasDot {
		fracPart = ""
	}
	if intPart == "" {
		intPart = "0"
	}
	for _, r := range fracPart {
		if r < '0' || r > '9' {
			return 0, 0, fmt.Errorf("invalid number %q", s)
		}
	}

	den64 := uint64(1)
	for range fracPart {
		den64 *= 10
	}
	digits := intPart + fracPart
	n64, err := strconv.ParseUint(digits, 10, 64)
	if err != nil {
		return 0, 0, fmt.Errorf("invalid number %q: %w", s, err)
	}
	if n64 == 0 {
		return 0, 0, fmt.Errorf("f-number must be positive: %q", s)
	}

	rn, rd := reduceRational(n64, den64)
	if rn > math.MaxUint32 || rd > math.MaxUint32 {
		return 0, 0, fmt.Errorf("value %q out of range", s)
	}
	return uint32(rn), uint32(rd), nil
}

// apexFromFNumber computes the ApertureValue APEX fraction (Av = 2*log2(N))
// for the given FNumber, returned as a reduced rational with a fixed
// denominator scale for precision.
func apexFromFNumber(num, den uint32) (apexNum, apexDen uint32, err error) {
	if den == 0 || num == 0 {
		return 0, 0, fmt.Errorf("invalid FNumber %d/%d", num, den)
	}
	n := float64(num) / float64(den)
	av := 2 * math.Log2(n)
	if av < 0 {
		// Apertures wider than f/1.0 are vanishingly rare in practice;
		// ApertureValue is stored as an unsigned RATIONAL by spec.
		return 0, 0, fmt.Errorf("computed negative ApertureValue (%.4f) for FNumber %d/%d", av, num, den)
	}
	const scale = 1000000
	rn, rd := reduceRational(uint64(math.Round(av*scale)), scale)
	if rn > math.MaxUint32 || rd > math.MaxUint32 {
		return 0, 0, fmt.Errorf("ApertureValue out of range")
	}
	return uint32(rn), uint32(rd), nil
}

func formatRational(num, den uint32) string {
	if den == 0 {
		return fmt.Sprintf("%d/0", num)
	}
	v := float64(num) / float64(den)
	return fmt.Sprintf("%g (%d/%d)", v, num, den)
}
