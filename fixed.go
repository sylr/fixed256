package fixed

// release under the terms of file license.txt

import (
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"strconv"
	"strings"

	"github.com/holiman/uint256"
)

// Fixed is a fixed precision number backed by uint256 (supports signed values via two's complement). It supports NaN.
type Fixed struct {
	fp uint256.Int
}

// the following constants can be changed to configure a different number of decimal places - these are
// the only required changes.

const nPlaces = 18
const scaleInt = int64(1_000_000_000_000_000_000)
const zeros = "000000000000000000"

var scaleU256 = uint256.NewInt(1_000_000_000_000_000_000)
var halfScale = uint256.NewInt(500_000_000_000_000_000)

// NaN sentinel: 2^255 - 1 (max positive in two's complement, analogous to max int64)
var nanVal uint256.Int

var NaN Fixed
var ZERO = Fixed{}

var pow10 [nPlaces + 1]uint64

func init() {
	nanVal.SetAllOne()
	nanVal.Rsh(&nanVal, 1) // 2^255 - 1
	NaN = Fixed{fp: nanVal}

	pow10[0] = 1
	for i := 1; i <= nPlaces; i++ {
		pow10[i] = pow10[i-1] * 10
	}
}

var errTooLarge = errors.New("significand too large")
var errFormat = errors.New("invalid encoding")

// isValidResult checks that an absolute (unsigned) result fits in the signed positive range
func isValidResult(v *uint256.Int) bool {
	return v.Cmp(&nanVal) < 0
}

// signBit is the mask for the sign bit in the most-significant limb of uint256.Int
const signBit = uint64(1) << 63

// checkSignedAddOverflow detects signed overflow via sign-bit inspection.
// Overflow occurs when both operands have the same sign but the result differs.
func checkSignedAddOverflow(a, b, result *uint256.Int) bool {
	return ((a[3] ^ result[3]) & (b[3] ^ result[3]) & signBit) != 0
}

// checkSignedSubOverflow detects signed overflow via sign-bit inspection.
// Overflow occurs when operands have different signs and the result sign differs from a.
func checkSignedSubOverflow(a, b, result *uint256.Int) bool {
	return ((a[3] ^ b[3]) & (a[3] ^ result[3]) & signBit) != 0
}

// signedAbs returns the absolute value for signed (two's complement) interpretation
func signedAbs(v *uint256.Int) uint256.Int {
	var result uint256.Int
	if v.Sign() < 0 {
		result.Neg(v)
	} else {
		result.Set(v)
	}
	return result
}

// NewS creates a new Fixed from a string, returning NaN if the string could not be parsed
func NewS(s string) Fixed {
	f, _ := NewSErr(s)
	return f
}

// NewSErr creates a new Fixed from a string, returning NaN, and error if the string could not be parsed
func NewSErr(s string) (Fixed, error) {
	if strings.ContainsAny(s, "eE") {
		f, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return NaN, err
		}
		return NewF(f), nil
	}
	if "NaN" == s {
		return NaN, nil
	}

	negative := false
	if len(s) > 0 && s[0] == '-' {
		negative = true
		s = s[1:]
	}

	period := strings.Index(s, ".")
	var intPart uint256.Int
	var fracVal uint64

	if period == -1 {
		cleaned := strings.ReplaceAll(s, "_", "")
		if len(cleaned) > 0 {
			var parsed *uint256.Int
			var err error
			if strings.HasPrefix(cleaned, "0x") || strings.HasPrefix(cleaned, "0X") {
				parsed, err = uint256.FromHex(cleaned)
			} else {
				parsed, err = uint256.FromDecimal(cleaned)
			}
			if err != nil {
				return NaN, errors.New("cannot parse")
			}
			intPart = *parsed
		}
	} else {
		intStr := s[:period]
		intStr = strings.ReplaceAll(intStr, "_", "")
		if len(intStr) > 0 {
			var parsed *uint256.Int
			var err error
			if strings.HasPrefix(intStr, "0x") || strings.HasPrefix(intStr, "0X") {
				parsed, err = uint256.FromHex(intStr)
			} else {
				parsed, err = uint256.FromDecimal(intStr)
			}
			if err != nil {
				return NaN, errors.New("cannot parse")
			}
			intPart = *parsed
		}

		fs := s[period+1:]
		fs = strings.ReplaceAll(fs, "_", "")
		fs = fs + zeros[:max(0, nPlaces-len(fs))]
		f, err := strconv.ParseUint(fs[:nPlaces], 10, 64)
		if err != nil {
			return NaN, errors.New("cannot parse")
		}
		fracVal = f
	}

	// result = intPart * scale + fracVal
	var result uint256.Int
	var overflow bool
	_, overflow = result.MulOverflow(&intPart, scaleU256)
	if overflow {
		return NaN, errTooLarge
	}
	var frac uint256.Int
	frac.SetUint64(fracVal)
	_, overflow = result.AddOverflow(&result, &frac)
	if overflow {
		return NaN, errTooLarge
	}

	// Check for NaN sentinel collision or sign-bit overflow
	if !isValidResult(&result) {
		return NaN, errTooLarge
	}

	if negative {
		result.Neg(&result)
	}

	return Fixed{fp: result}, nil
}

// Parse creates a new Fixed from a string, returning NaN, and error if the string could not be parsed. Same as NewSErr
// but more standard naming
func Parse(s string) (Fixed, error) {
	return NewSErr(s)
}

// MustParse creates a new Fixed from a string, and panics if the string could not be parsed
func MustParse(s string) Fixed {
	f, err := NewSErr(s)
	if err != nil {
		panic(err)
	}
	return f
}

// NewF creates a Fixed from a float64
func NewF(f float64) Fixed {
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return NaN
	}
	// Fast path: format into stack buffer and parse directly (avoids NewSErr overhead)
	var buf [32]byte
	b := strconv.AppendFloat(buf[:0], f, 'f', -1, 64)
	return parseDecimalBytes(b)
}

// parseDecimalBytes is a fast decimal parser for NewF output (no hex, no underscore, no NaN handling)
func parseDecimalBytes(b []byte) Fixed {
	negative := false
	if len(b) > 0 && b[0] == '-' {
		negative = true
		b = b[1:]
	}

	var intPart uint256.Int
	var fracVal uint64
	dot := -1
	for i, c := range b {
		if c == '.' {
			dot = i
			break
		}
	}

	if dot == -1 {
		// Integer only
		parsed, err := uint256.FromDecimal(string(b))
		if err != nil {
			return NaN
		}
		intPart = *parsed
	} else {
		if dot > 0 {
			parsed, err := uint256.FromDecimal(string(b[:dot]))
			if err != nil {
				return NaN
			}
			intPart = *parsed
		}
		fs := b[dot+1:]
		// Pad or truncate to nPlaces
		var fracBuf [nPlaces]byte
		copy(fracBuf[:], fs)
		for i := len(fs); i < nPlaces; i++ {
			fracBuf[i] = '0'
		}
		n := min(len(fs), nPlaces)
		_ = n
		var err error
		fracVal, err = strconv.ParseUint(string(fracBuf[:nPlaces]), 10, 64)
		if err != nil {
			return NaN
		}
	}

	var result uint256.Int
	var overflow bool
	_, overflow = result.MulOverflow(&intPart, scaleU256)
	if overflow {
		return NaN
	}
	var frac uint256.Int
	frac.SetUint64(fracVal)
	_, overflow = result.AddOverflow(&result, &frac)
	if overflow {
		return NaN
	}
	if !isValidResult(&result) {
		return NaN
	}
	if negative {
		result.Neg(&result)
	}
	return Fixed{fp: result}
}

// NewI creates a Fixed for an integer, moving the decimal point n places to the left
// For example, NewI(123,1) becomes 12.3. If n > nPlaces, the value is truncated
func NewI(i int64, n uint) Fixed {
	if n > nPlaces {
		d := int64(math.Pow10(int(n - nPlaces)))
		i = i / d
		n = nPlaces
	}
	neg := i < 0
	var abs uint64
	if neg {
		abs = uint64(-i) // works for MinInt64 due to Go two's complement wrapping
	} else {
		abs = uint64(i)
	}
	var fp uint256.Int
	fp.SetUint64(abs)
	mult := uint256.NewInt(pow10[nPlaces-n])
	_, overflow := fp.MulOverflow(&fp, mult)
	if overflow || !isValidResult(&fp) {
		return NaN
	}
	if neg {
		fp.Neg(&fp)
	}
	return Fixed{fp: fp}
}

func (f Fixed) IsNaN() bool {
	return f.fp.Eq(&nanVal)
}

func (f Fixed) IsZero() bool {
	return f.fp.IsZero()
}

// Sign returns:
//
//	-1 if f <  0
//	 0 if f == 0 or NaN
//	+1 if f >  0
func (f Fixed) Sign() int {
	if f.IsNaN() {
		return 0
	}
	return f.fp.Sign()
}

// Decimals returns the number of decimal places in the Fixed.
func (f Fixed) Decimals() int {
	if f.IsNaN() || f.IsZero() {
		return 0
	}
	abs := signedAbs(&f.fp)
	var mod uint256.Int
	mod.Mod(&abs, scaleU256)
	if mod.IsZero() {
		return 0
	}
	frac := mod.Uint64()
	for i := 1; i < nPlaces; i++ {
		if frac%pow10[nPlaces-i] == 0 {
			return i
		}
	}
	return nPlaces
}

// Float converts the Fixed to a float64
func (f Fixed) Float() float64 {
	if f.IsNaN() {
		return math.NaN()
	}
	s := f.fp.Sign()
	if s == 0 {
		return 0
	}
	abs := signedAbs(&f.fp)
	if abs.IsUint64() {
		v := float64(abs.Uint64()) / float64(scaleInt)
		if s < 0 {
			return -v
		}
		return v
	}
	// Large value: use big.Int -> big.Float
	bi := abs.ToBig()
	bf := new(big.Float).SetInt(bi)
	bf.Quo(bf, new(big.Float).SetInt64(scaleInt))
	v, _ := bf.Float64()
	if s < 0 {
		return -v
	}
	return v
}

// Add adds f0 to f producing a Fixed. If either operand is NaN, NaN is returned
func (f Fixed) Add(f0 Fixed) Fixed {
	if f.IsNaN() || f0.IsNaN() {
		return NaN
	}
	var result uint256.Int
	result.Add(&f.fp, &f0.fp)
	if result.Eq(&nanVal) || checkSignedAddOverflow(&f.fp, &f0.fp, &result) {
		return NaN
	}
	return Fixed{fp: result}
}

// Sub subtracts f0 from f producing a Fixed. If either operand is NaN, NaN is returned
func (f Fixed) Sub(f0 Fixed) Fixed {
	if f.IsNaN() || f0.IsNaN() {
		return NaN
	}
	var result uint256.Int
	result.Sub(&f.fp, &f0.fp)
	if result.Eq(&nanVal) || checkSignedSubOverflow(&f.fp, &f0.fp, &result) {
		return NaN
	}
	return Fixed{fp: result}
}

// Abs returns the absolute value of f. If f is NaN, NaN is returned
func (f Fixed) Abs() Fixed {
	if f.IsNaN() {
		return NaN
	}
	if f.Sign() >= 0 {
		return f
	}
	var result uint256.Int
	result.Neg(&f.fp)
	return Fixed{fp: result}
}

// Mul multiplies f by f0 returning a Fixed. If either operand is NaN, NaN is returned
func (f Fixed) Mul(f0 Fixed) Fixed {
	if f.IsNaN() || f0.IsNaN() {
		return NaN
	}

	// Determine result sign
	resultNeg := (f.Sign() < 0) != (f0.Sign() < 0)

	// Work with absolute values
	a := signedAbs(&f.fp)
	b := signedAbs(&f0.fp)

	// Split into integer and fractional parts (single DivMod per operand)
	var aInt, aFrac, bInt, bFrac uint256.Int
	aInt.DivMod(&a, scaleU256, &aFrac)
	bInt.DivMod(&b, scaleU256, &bFrac)

	// result = aInt*bInt*scale + aFrac*bInt + aInt*bFrac + (aFrac*bFrac + halfScale) / scale
	var result, tmp uint256.Int
	var overflow bool

	// aInt * bInt (overflow check on the dominant term)
	_, overflow = tmp.MulOverflow(&aInt, &bInt)
	if overflow {
		return NaN
	}
	// * scale
	_, overflow = result.MulOverflow(&tmp, scaleU256)
	if overflow {
		return NaN
	}

	// + aFrac * bInt
	tmp.Mul(&aFrac, &bInt)
	_, overflow = result.AddOverflow(&result, &tmp)
	if overflow {
		return NaN
	}

	// + aInt * bFrac
	tmp.Mul(&aInt, &bFrac)
	_, overflow = result.AddOverflow(&result, &tmp)
	if overflow {
		return NaN
	}

	// + (aFrac * bFrac + halfScale) / scale
	tmp.Mul(&aFrac, &bFrac)
	tmp.Add(&tmp, halfScale)
	tmp.Div(&tmp, scaleU256)
	result.Add(&result, &tmp)

	// Final range check
	if !isValidResult(&result) {
		return NaN
	}

	if resultNeg && !result.IsZero() {
		result.Neg(&result)
	}

	return Fixed{fp: result}
}

// Div divides f by f0 returning a Fixed. If either operand is NaN, NaN is returned
func (f Fixed) Div(f0 Fixed) Fixed {
	if f.IsNaN() || f0.IsNaN() {
		return NaN
	}
	if f0.IsZero() {
		return NaN
	}

	// Determine result sign
	resultNeg := (f.Sign() < 0) != (f0.Sign() < 0)

	// Work with absolute values
	a := signedAbs(&f.fp)
	b := signedAbs(&f0.fp)

	// result = (a * scale + b/2) / b  (with rounding)
	var result uint256.Int
	var scaled uint256.Int
	var overflow bool
	_, overflow = scaled.MulOverflow(&a, scaleU256)
	if !overflow {
		// Fast path: a * scale fits in uint256
		var halfB uint256.Int
		halfB.Rsh(&b, 1)
		scaled.Add(&scaled, &halfB)
		result.Div(&scaled, &b)
	} else {
		// Slow path: use big.Int to avoid intermediate overflow
		aBig := a.ToBig()
		bBig := b.ToBig()
		scaleBig := new(big.Int).SetInt64(scaleInt)
		aBig.Mul(aBig, scaleBig)
		halfB := new(big.Int).Rsh(bBig, 1)
		aBig.Add(aBig, halfB)
		aBig.Div(aBig, bBig)
		r, ov := uint256.FromBig(aBig)
		if ov {
			return NaN
		}
		result = *r
	}

	// Final range check
	if !isValidResult(&result) {
		return NaN
	}

	if resultNeg && !result.IsZero() {
		result.Neg(&result)
	}

	return Fixed{fp: result}
}

// Mod returns the remainder of f divided by f0. If either operand is NaN, NaN is returned
func (f Fixed) Mod(f0 Fixed) Fixed {
	if f.IsNaN() || f0.IsNaN() {
		return NaN
	}
	if f0.IsZero() {
		return NaN
	}
	var result uint256.Int
	result.SMod(&f.fp, &f0.fp)
	return Fixed{fp: result}
}

// Round returns a rounded (half-up, away from zero) to n decimal places
func (f Fixed) Round(n int) Fixed {
	if f.IsNaN() {
		return NaN
	}
	if n < 0 || n >= nPlaces {
		return f
	}

	neg := f.Sign() < 0
	abs := signedAbs(&f.fp)

	var fraction, intpart uint256.Int
	fraction.Mod(&abs, scaleU256)
	intpart.Sub(&abs, &fraction)

	divisor1 := uint256.NewInt(pow10[nPlaces-n-1])
	divisor2 := uint256.NewInt(pow10[nPlaces-n])

	var f0 uint256.Int
	f0.Div(&fraction, divisor1)

	var ten = uint256.NewInt(10)
	var digit uint256.Int
	digit.Mod(&f0, ten)

	f0.Div(&f0, ten)

	if digit.Uint64() >= 5 {
		one := uint256.NewInt(1)
		f0.Add(&f0, one)
	}

	f0.Mul(&f0, divisor2)

	var result uint256.Int
	result.Add(&intpart, &f0)

	// Check that rounding didn't push past the valid range
	if !isValidResult(&result) {
		return NaN
	}

	if neg && !result.IsZero() {
		result.Neg(&result)
	}

	return Fixed{fp: result}
}

// Equal returns true if the f == f0. If either operand is NaN, false is returned. Use IsNaN() to test for NaN
func (f Fixed) Equal(f0 Fixed) bool {
	if f.IsNaN() || f0.IsNaN() {
		return false
	}
	return f.Cmp(f0) == 0
}

// GreaterThan tests Cmp() for 1
func (f Fixed) GreaterThan(f0 Fixed) bool {
	return f.Cmp(f0) == 1
}

// GreaterThaOrEqual tests Cmp() for 1 or 0
func (f Fixed) GreaterThanOrEqual(f0 Fixed) bool {
	cmp := f.Cmp(f0)
	return cmp == 1 || cmp == 0
}

// LessThan tests Cmp() for -1
func (f Fixed) LessThan(f0 Fixed) bool {
	return f.Cmp(f0) == -1
}

// LessThan tests Cmp() for -1 or 0
func (f Fixed) LessThanOrEqual(f0 Fixed) bool {
	cmp := f.Cmp(f0)
	return cmp == -1 || cmp == 0
}

// ClampMin returns f if f > f0, otherwise f0
func (f Fixed) ClampMin(f0 Fixed) Fixed {
	if f.GreaterThan(f0) {
		return f
	} else {
		return f0
	}
}

// ClampMax returns f if f < f0, otherwise f0
func (f Fixed) ClampMax(f0 Fixed) Fixed {
	if f.LessThan(f0) {
		return f
	} else {
		return f0
	}
}

// Cmp compares two Fixed.
// If f == f0, return 0.
// If f > f0, return 1.
// If f < f0, return -1.
// If both are NaN, return 0.
// If f is NaN, return 1.
// If f0 is NaN, return -1.
func (f Fixed) Cmp(f0 Fixed) int {
	if f.IsNaN() && f0.IsNaN() {
		return 0
	}
	if f.IsNaN() {
		return 1
	}
	if f0.IsNaN() {
		return -1
	}

	if f.fp.Eq(&f0.fp) {
		return 0
	}
	if f.fp.Slt(&f0.fp) {
		return -1
	}
	return 1
}

// String converts a Fixed to a string, dropping trailing zeros
func (f Fixed) String() string {
	s, point := f.tostr()
	if point == -1 {
		return s
	}
	index := len(s) - 1
	for ; index != point; index-- {
		if s[index] != '0' {
			return s[:index+1]
		}
	}
	return s[:point]
}

// StringN converts a Fixed to a String with a specified number of decimal places, truncating as required
func (f Fixed) StringN(decimals int) string {
	s, point := f.tostr()

	if point == -1 {
		return s
	}
	if decimals == 0 {
		return s[:point]
	} else {
		return s[:point+decimals+1]
	}
}

func (f Fixed) tostr() (string, int) {
	if f.fp.IsZero() {
		return "0." + zeros, 1
	}
	if f.IsNaN() {
		return "NaN", -1
	}

	neg := (f.fp[3] & signBit) != 0
	abs := signedAbs(&f.fp)
	s := abs.Dec()

	// Pad s so it has at least nPlaces+1 digits (for the integer "0" before decimal)
	for len(s) <= nPlaces {
		s = "0" + s
	}

	intEnd := len(s) - nPlaces

	// Build result into a stack buffer (sign + digits + dot)
	var buf [80]byte
	w := buf[:0]

	if neg {
		w = append(w, '-')
	}
	w = append(w, s[:intEnd]...)
	pointPos := len(w)
	w = append(w, '.')
	w = append(w, s[intEnd:]...)

	return string(w), pointPos
}

// Int return the integer portion of the Fixed, or 0 if NaN or the value exceeds int64 range
func (f Fixed) Int() int64 {
	if f.IsNaN() {
		return 0
	}
	neg := (f.fp[3] & signBit) != 0
	abs := signedAbs(&f.fp)
	var intPart uint256.Int
	intPart.Div(&abs, scaleU256)
	if !intPart.IsUint64() {
		return 0
	}
	u := intPart.Uint64()
	if neg {
		if u > uint64(math.MaxInt64)+1 {
			return 0
		}
		return -int64(u) // safe: wraps correctly for u == 2^63 (MinInt64)
	}
	if u > uint64(math.MaxInt64) {
		return 0
	}
	return int64(u)
}

// Frac return the fractional portion of the Fixed, or NaN if NaN
func (f Fixed) Frac() float64 {
	if f.IsNaN() {
		return math.NaN()
	}
	abs := signedAbs(&f.fp)
	var mod uint256.Int
	mod.Mod(&abs, scaleU256)
	frac := float64(mod.Uint64()) / float64(scaleInt)
	if f.fp.Sign() < 0 {
		frac = -frac
	}
	return frac
}

// UnmarshalBinary implements the encoding.BinaryUnmarshaler interface
func (f *Fixed) UnmarshalBinary(data []byte) error {
	if len(data) != 32 {
		return errFormat
	}
	f.fp.SetBytes(data)
	return nil
}

// MarshalBinary implements the encoding.BinaryMarshaler interface.
func (f Fixed) MarshalBinary() (data []byte, err error) {
	b := f.fp.Bytes32()
	return b[:], nil
}

// WriteTo write the Fixed to an io.Writer, returning the number of bytes written
func (f Fixed) WriteTo(w io.ByteWriter) error {
	b := f.fp.Bytes32()
	for _, v := range b {
		if err := w.WriteByte(v); err != nil {
			return err
		}
	}
	return nil
}

// ReadFrom reads a Fixed from an io.Reader
func ReadFrom(r io.ByteReader) (Fixed, error) {
	var b [32]byte
	for i := range b {
		v, err := r.ReadByte()
		if err != nil {
			return NaN, err
		}
		b[i] = v
	}
	var fp uint256.Int
	fp.SetBytes(b[:])
	return Fixed{fp: fp}, nil
}

// UnmarshalJSON implements the json.Unmarshaler interface.
func (f *Fixed) UnmarshalJSON(bytes []byte) error {
	s := string(bytes)
	if s == "null" {
		return nil
	}
	if s == "\"NaN\"" {
		*f = NaN
		return nil
	}

	fixed, err := NewSErr(s)
	*f = fixed
	if err != nil {
		return fmt.Errorf("Error decoding string '%s': %s", s, err)
	}
	return nil
}

// MarshalJSON implements the json.Marshaler interface.
func (f Fixed) MarshalJSON() ([]byte, error) {
	if f.IsNaN() {
		return []byte("\"NaN\""), nil
	}
	s, _ := f.tostr()
	return []byte(s), nil
}

// Min returns the smaller of f and f0.
func Min(f, f0 Fixed) Fixed {
	if f.Cmp(f0) == -1 {
		return f
	}
	return f0
}

// Max returns the larger of f and f0.
func Max(f, f0 Fixed) Fixed {
	if f.Cmp(f0) == 1 {
		return f
	}
	return f0
}
