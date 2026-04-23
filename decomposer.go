package fixed

import (
	"errors"
	"fmt"

	"github.com/golang-sql/decomposer"
	"github.com/holiman/uint256"
)

var _ decomposer.Decimal = (*Fixed)(nil)

// Decompose returns the internal decimal state into parts.
// If the provided buf has sufficient capacity, buf may be returned as the coefficient with
// the value set and length set as appropriate.
func (f Fixed) Decompose(buf []byte) (form byte, negative bool, coefficient []byte, exponent int32) {
	if f.IsNaN() {
		form = 2
		return
	}
	if f.fp.IsZero() {
		return
	}

	abs := signedAbs(&f.fp)
	negative = f.fp.Sign() < 0

	b := abs.Bytes32()
	// Trim leading zeros
	start := 0
	for start < 31 && b[start] == 0 {
		start++
	}
	trimmed := 32 - start
	if cap(buf) >= trimmed {
		coefficient = buf[:trimmed]
	} else {
		coefficient = make([]byte, trimmed)
	}
	copy(coefficient, b[start:])

	exponent = -nPlaces
	return
}

// Compose sets the internal decimal value from parts. If the value cannot be
// represented then an error should be returned.
func (f *Fixed) Compose(form byte, negative bool, coefficient []byte, exponent int32) (err error) {
	if f == nil {
		return errors.New("Fixed must not be nil")
	}
	switch form {
	default:
		return errors.New("invalid form")
	case 0:
		// Finite form, see below.
	case 1:
		// Infinite form, turn into NaN.
		f.fp = nanVal
		return nil
	case 2:
		f.fp = nanVal
		return nil
	}
	// Finite form.

	if len(coefficient) == 0 {
		f.fp.Clear()
		return nil
	}

	var c uint256.Int
	if len(coefficient) > 32 {
		// Check that leading bytes are zero
		for i := 0; i < len(coefficient)-32; i++ {
			if coefficient[i] != 0 {
				return fmt.Errorf("coefficent too large")
			}
		}
	}
	c.SetBytes(coefficient)

	dividePower := int(exponent) + nPlaces
	ct := dividePower
	if ct < 0 {
		ct = -ct
	}
	var power uint256.Int
	power.SetUint64(1)
	ten := uint256.NewInt(10)
	for i := 0; i < ct; i++ {
		power.Mul(&power, ten)
	}

	if dividePower < 0 {
		var checkC uint256.Int
		checkC.Set(&c)
		c.Div(&c, &power)
		var verify uint256.Int
		verify.Mul(&c, &power)
		if !verify.Eq(&checkC) {
			return fmt.Errorf("unable to store decimal, greater than %d decimals", nPlaces)
		}
	} else if dividePower > 0 {
		var checkC uint256.Int
		checkC.Set(&c)
		c.Mul(&c, &power)
		var verify uint256.Int
		verify.Div(&c, &power)
		if !verify.Eq(&checkC) {
			return fmt.Errorf("unable to store decimal, too large")
		}
	}
	// Validate against NaN sentinel and signed range
	if !isValidResult(&c) {
		return fmt.Errorf("coefficient too large for signed range")
	}
	f.fp = c
	if negative {
		f.fp.Neg(&f.fp)
	}
	return nil
}
