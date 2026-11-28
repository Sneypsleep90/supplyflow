package catalog

import (
	"errors"
	"math"
	"math/big"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgtype"
)

// QuantityScale is the number of thousandths in one base unit.
const QuantityScale int64 = 1000

// MaxQuantity is the largest supported quantity: 999999999999999.999 base units.
const MaxQuantity Quantity = 999999999999999999

// Quantity stores thousandths of a kilogram, liter, or piece without rounding.
type Quantity int64

// ParseQuantity accepts unsigned decimal quantities with at most three fractional digits.
func ParseQuantity(value string) (Quantity, error) {
	wholeText, fractionText, hasFraction := strings.Cut(value, ".")
	invalidPrecision := hasFraction && (len(fractionText) == 0 || len(fractionText) > 3)
	whole, ok := parseDigits(wholeText, int64(MaxQuantity)/QuantityScale)
	if !ok || invalidPrecision {
		return 0, quantityInputError()
	}

	var fraction int64
	if hasFraction {
		fraction, ok = parseDigits(fractionText, QuantityScale-1)
		if !ok {
			return 0, quantityInputError()
		}
		for range 3 - len(fractionText) {
			fraction *= 10
		}
	}
	return Quantity(whole*QuantityScale + fraction), nil
}

func (q Quantity) String() string {
	whole := int64(q) / QuantityScale
	fraction := int64(q) % QuantityScale
	sign := ""
	if q < 0 {
		sign = "-"
		whole = -whole
		fraction = -fraction
	}
	result := sign + strconv.FormatInt(whole, 10)
	if fraction == 0 {
		return result
	}
	fractionText := strconv.FormatInt(fraction, 10)
	fractionText = strings.Repeat("0", 3-len(fractionText)) + fractionText
	return result + "." + strings.TrimRight(fractionText, "0")
}

// Numeric preserves the exact thousandths representation for PostgreSQL.
func (q Quantity) Numeric() pgtype.Numeric {
	return pgtype.Numeric{Int: big.NewInt(int64(q)), Exp: -3, Valid: true}
}

// QuantityFromNumeric rejects rounding, non-finite values, and unsupported quantities.
func QuantityFromNumeric(value pgtype.Numeric) (Quantity, error) {
	invalidNumber := !value.Valid || value.NaN || value.InfinityModifier != pgtype.Finite
	if invalidNumber || value.Int == nil {
		return 0, quantityInputError()
	}
	if value.Int.Sign() < 0 {
		return 0, quantityInputError()
	}
	if value.Int.Sign() == 0 {
		return 0, nil
	}

	shift := int64(value.Exp) + 3
	if shift >= 0 {
		// Any nonzero coefficient times 10^18 exceeds MaxQuantity. Bound the
		// exponent before multiplication so untrusted exponents cannot allocate.
		if shift > 17 || !value.Int.IsInt64() {
			return 0, quantityInputError()
		}
		quantity := value.Int.Int64()
		if quantity > int64(MaxQuantity) {
			return 0, quantityInputError()
		}
		for range shift {
			if quantity > int64(MaxQuantity)/10 {
				return 0, quantityInputError()
			}
			quantity *= 10
		}
		return Quantity(quantity), nil
	}

	// Inspect existing coefficient digits instead of constructing 10^(-shift),
	// whose size could otherwise be determined by an arbitrary int32 exponent.
	digits := value.Int.String()
	cut := int64(len(digits)) + shift
	if cut <= 0 || cut > 18 {
		return 0, quantityInputError()
	}
	for _, digit := range digits[cut:] {
		if digit != '0' {
			return 0, quantityInputError()
		}
	}
	quantity, ok := parseDigits(digits[:cut], int64(MaxQuantity))
	if !ok {
		return 0, quantityInputError()
	}
	return Quantity(quantity), nil
}

// ParseMoney accepts a nonnegative integer number of kopecks.
func ParseMoney(value string) (int64, error) {
	amount, ok := parseDigits(value, math.MaxInt64)
	if !ok {
		return 0, errors.New("Цена должна быть целым неотрицательным числом копеек без знаков и разделителей.")
	}
	return amount, nil
}

// FormatMoney renders kopecks as rubles without floating-point arithmetic.
func FormatMoney(amount int64) string {
	rubles, kopecks := amount/100, amount%100
	sign := ""
	if amount < 0 {
		sign = "-"
		rubles = -rubles
		kopecks = -kopecks
	}
	fraction := strconv.FormatInt(kopecks, 10)
	if len(fraction) == 1 {
		fraction = "0" + fraction
	}
	return sign + strconv.FormatInt(rubles, 10) + "." + fraction + " ₽"
}

// ValidateQuantities checks catalog units, order increments, and optional packaging.
func ValidateQuantities(
	unit string,
	stock Quantity,
	minimum Quantity,
	multiple Quantity,
	packageSize *Quantity,
) error {
	switch unit {
	case "kg", "l", "pcs":
	default:
		return errors.New("Единица измерения должна быть kg, l или pcs.")
	}
	if stock < 0 || stock > MaxQuantity {
		return errors.New("Остаток должен быть неотрицательным и не превышать 999999999999999.999.")
	}
	if minimum <= 0 || minimum > MaxQuantity {
		return errors.New("Минимальный заказ должен быть больше нуля и не превышать 999999999999999.999.")
	}
	if multiple <= 0 || multiple > MaxQuantity {
		return errors.New("Кратность заказа должна быть больше нуля и не превышать 999999999999999.999.")
	}
	if minimum%multiple != 0 {
		return errors.New("Минимальный заказ должен быть кратен шагу заказа.")
	}
	if unit == "pcs" {
		fractionalStock := int64(stock)%QuantityScale != 0
		fractionalMinimum := int64(minimum)%QuantityScale != 0
		fractionalMultiple := int64(multiple)%QuantityScale != 0
		if fractionalStock || fractionalMinimum || fractionalMultiple {
			return errors.New("Для штучного товара остаток, минимум и кратность должны быть целыми числами.")
		}
	}
	if packageSize == nil {
		return nil
	}
	pack := *packageSize
	if pack <= 0 || pack > MaxQuantity {
		return errors.New("Размер упаковки должен быть больше нуля и не превышать 999999999999999.999.")
	}
	if unit == "pcs" && int64(pack)%QuantityScale != 0 {
		return errors.New("Размер упаковки штучного товара должен быть целым числом.")
	}
	unpackagedStock := stock%pack != 0
	unpackagedMinimum := minimum%pack != 0
	unpackagedMultiple := multiple%pack != 0
	if unpackagedStock || unpackagedMinimum || unpackagedMultiple {
		return errors.New("Остаток, минимальный заказ и кратность должны делиться на размер упаковки без остатка.")
	}
	return nil
}

func quantityInputError() error {
	return errors.New("Количество должно быть от 0 до 999999999999999.999 с точностью до 3 знаков после точки.")
}

func parseDigits(value string, maximum int64) (int64, bool) {
	if value == "" {
		return 0, false
	}
	var result int64
	for i := range len(value) {
		if value[i] < '0' || value[i] > '9' {
			return 0, false
		}
		digit := int64(value[i] - '0')
		wouldOverflow := result > maximum/10 || (result == maximum/10 && digit > maximum%10)
		if wouldOverflow {
			return 0, false
		}
		result = result*10 + digit
	}
	return result, true
}
