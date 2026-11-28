package catalog

import (
	"math"
	"math/big"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgtype"
)

func TestParseQuantity(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		input string
		want  Quantity
	}{
		{name: "zero", input: "0", want: 0},
		{name: "fractional zero", input: "0.000", want: 0},
		{name: "whole unit", input: "1", want: 1000},
		{name: "one thousandth", input: "0.001", want: 1},
		{name: "fraction", input: "0.125", want: 125},
		{name: "one decimal", input: "12.3", want: 12300},
		{name: "two decimals", input: "12.34", want: 12340},
		{name: "leading zeros", input: "000001.200", want: 1200},
		{name: "maximum", input: "999999999999999.999", want: MaxQuantity},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := ParseQuantity(tt.input)
			if err != nil {
				t.Fatalf("ParseQuantity(%q): %v", tt.input, err)
			}
			if got != tt.want {
				t.Errorf("ParseQuantity(%q) = %d, want %d", tt.input, int64(got), int64(tt.want))
			}
		})
	}
}

func TestParseQuantityRejectsInvalidInput(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		input string
	}{
		{name: "empty", input: ""},
		{name: "no digits", input: "."},
		{name: "missing integer", input: ".125"},
		{name: "missing fraction", input: "1."},
		{name: "extra precision", input: "0.0001"},
		{name: "extra zero precision", input: "1.0000"},
		{name: "negative", input: "-1"},
		{name: "negative zero", input: "-0"},
		{name: "positive sign", input: "+1"},
		{name: "whitespace", input: " 1"},
		{name: "newline", input: "1\n"},
		{name: "comma", input: "1,25"},
		{name: "exponent", input: "1e3"},
		{name: "NaN", input: "NaN"},
		{name: "infinity", input: "Infinity"},
		{name: "multiple points", input: "1.2.3"},
		{name: "Unicode digits", input: "١"},
		{name: "range overflow", input: "1000000000000000"},
		{name: "integer overflow", input: strings.Repeat("9", 100)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := ParseQuantity(tt.input); err == nil {
				t.Errorf("ParseQuantity(%q) accepted invalid input", tt.input)
			}
		})
	}
}

func TestQuantityString(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		value Quantity
		want  string
	}{
		{name: "zero", value: 0, want: "0"},
		{name: "thousandth", value: 1, want: "0.001"},
		{name: "hundredth", value: 10, want: "0.01"},
		{name: "tenth", value: 100, want: "0.1"},
		{name: "whole", value: 12000, want: "12"},
		{name: "fraction", value: 12345, want: "12.345"},
		{name: "maximum", value: MaxQuantity, want: "999999999999999.999"},
		{name: "negative fraction", value: -125, want: "-0.125"},
		{name: "negative whole", value: -1000, want: "-1"},
		{name: "minimum int64", value: Quantity(math.MinInt64), want: "-9223372036854775.808"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.value.String(); got != tt.want {
				t.Errorf("Quantity(%d).String() = %q, want %q", int64(tt.value), got, tt.want)
			}
		})
	}
}

func TestQuantityNumericRoundTrip(t *testing.T) {
	t.Parallel()
	for _, value := range []Quantity{0, 1, 125, 1000, MaxQuantity} {
		t.Run(value.String(), func(t *testing.T) {
			t.Parallel()
			numeric := value.Numeric()
			if !numeric.Valid || numeric.NaN || numeric.InfinityModifier != pgtype.Finite {
				t.Fatalf("Numeric() returned invalid or non-finite number: %+v", numeric)
			}
			if numeric.Exp != -3 || numeric.Int == nil || numeric.Int.Cmp(big.NewInt(int64(value))) != 0 {
				t.Fatalf("Numeric() = %+v; want coefficient %d with exponent -3", numeric, int64(value))
			}
			got, err := QuantityFromNumeric(numeric)
			if err != nil || got != value {
				t.Errorf("round trip = %d, %v; want %d", int64(got), err, int64(value))
			}
		})
	}
}

func TestQuantityFromNumeric(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		coefficient string
		exponent    int32
		want        Quantity
	}{
		{name: "integer", coefficient: "12", exponent: 0, want: 12000},
		{name: "positive exponent", coefficient: "12", exponent: 2, want: 1200000},
		{name: "trailing zero precision", coefficient: "120000", exponent: -5, want: 1200},
		{name: "extra zeros at minimum precision", coefficient: "1000", exponent: -6, want: 1},
		{name: "maximum coefficient above int64", coefficient: "9999999999999999990000", exponent: -7, want: MaxQuantity},
		{name: "zero huge positive exponent", coefficient: "0", exponent: math.MaxInt32, want: 0},
		{name: "zero huge negative exponent", coefficient: "0", exponent: math.MinInt32, want: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			coefficient, ok := new(big.Int).SetString(tt.coefficient, 10)
			if !ok {
				t.Fatal("invalid test coefficient")
			}
			got, err := QuantityFromNumeric(pgtype.Numeric{Int: coefficient, Exp: tt.exponent, Valid: true})
			if err != nil || got != tt.want {
				t.Errorf("QuantityFromNumeric() = %d, %v; want %d", int64(got), err, int64(tt.want))
			}
			if coefficient.String() != tt.coefficient {
				t.Error("QuantityFromNumeric mutated its input")
			}
		})
	}
}

func TestQuantityFromNumericRejectsInvalidNumbers(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		value pgtype.Numeric
	}{
		{name: "null", value: pgtype.Numeric{}},
		{name: "missing coefficient", value: pgtype.Numeric{Valid: true}},
		{name: "NaN", value: pgtype.Numeric{NaN: true, Valid: true}},
		{name: "infinity", value: pgtype.Numeric{InfinityModifier: pgtype.Infinity, Valid: true}},
		{name: "negative infinity", value: pgtype.Numeric{InfinityModifier: pgtype.NegativeInfinity, Valid: true}},
		{name: "negative", value: pgtype.Numeric{Int: big.NewInt(-1), Exp: -3, Valid: true}},
		{name: "extra precision", value: pgtype.Numeric{Int: big.NewInt(1), Exp: -4, Valid: true}},
		{name: "nonzero discarded precision", value: pgtype.Numeric{Int: big.NewInt(10001), Exp: -4, Valid: true}},
		{name: "coefficient overflow", value: pgtype.Numeric{Int: big.NewInt(1000000000000000000), Exp: -3, Valid: true}},
		{name: "multiplication overflow", value: pgtype.Numeric{Int: big.NewInt(1000000000000000), Valid: true}},
		{name: "huge positive exponent", value: pgtype.Numeric{Int: big.NewInt(1), Exp: math.MaxInt32, Valid: true}},
		{name: "huge negative exponent", value: pgtype.Numeric{Int: big.NewInt(1), Exp: math.MinInt32, Valid: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := QuantityFromNumeric(tt.value); err == nil {
				t.Error("QuantityFromNumeric accepted an invalid quantity")
			}
		})
	}
}

func TestParseMoney(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		input string
		want  int64
	}{
		{name: "zero", input: "0", want: 0},
		{name: "kopecks", input: "12345", want: 12345},
		{name: "leading zeros", input: "001", want: 1},
		{name: "maximum", input: "9223372036854775807", want: math.MaxInt64},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := ParseMoney(tt.input)
			if err != nil || got != tt.want {
				t.Errorf("ParseMoney(%q) = %d, %v; want %d", tt.input, got, err, tt.want)
			}
		})
	}
}

func TestParseMoneyRejectsInvalidInput(t *testing.T) {
	t.Parallel()
	for _, input := range []string{"", "-1", "+1", "1.00", "1,00", "1e2", "NaN", "Inf", " 1", "1\n", "١", "9223372036854775808"} {
		t.Run(input, func(t *testing.T) {
			t.Parallel()
			if _, err := ParseMoney(input); err == nil {
				t.Errorf("ParseMoney(%q) accepted invalid input", input)
			}
		})
	}
}

func TestFormatMoney(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		value int64
		want  string
	}{
		{name: "zero", value: 0, want: "0.00 ₽"},
		{name: "one kopeck", value: 1, want: "0.01 ₽"},
		{name: "rubles", value: 12345, want: "123.45 ₽"},
		{name: "maximum", value: math.MaxInt64, want: "92233720368547758.07 ₽"},
		{name: "negative", value: -1, want: "-0.01 ₽"},
		{name: "minimum", value: math.MinInt64, want: "-92233720368547758.08 ₽"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := FormatMoney(tt.value); got != tt.want {
				t.Errorf("FormatMoney(%d) = %q, want %q", tt.value, got, tt.want)
			}
		})
	}
}

func TestValidateQuantities(t *testing.T) {
	t.Parallel()
	pack250 := Quantity(250)
	pack2000 := Quantity(2000)
	zero := Quantity(0)
	negative := Quantity(-1000)
	overflow := MaxQuantity + 1
	tests := []struct {
		name     string
		unit     string
		stock    Quantity
		minimum  Quantity
		multiple Quantity
		pack     *Quantity
		wantErr  bool
	}{
		{name: "fractional kg", unit: "kg", stock: 1375, minimum: 250, multiple: 125},
		{name: "zero stock", unit: "l", stock: 0, minimum: 250, multiple: 125},
		{name: "packaged liters", unit: "l", stock: 2000, minimum: 1000, multiple: 500, pack: &pack250},
		{name: "whole pieces", unit: "pcs", stock: 12000, minimum: 4000, multiple: 2000, pack: &pack2000},
		{name: "maximum", unit: "kg", stock: MaxQuantity, minimum: 1, multiple: 1},
		{name: "unknown unit", unit: "box", stock: 1000, minimum: 1000, multiple: 1000, wantErr: true},
		{name: "negative stock", unit: "kg", stock: -1, minimum: 1000, multiple: 1000, wantErr: true},
		{name: "stock overflow", unit: "kg", stock: overflow, minimum: 1000, multiple: 1000, wantErr: true},
		{name: "zero minimum", unit: "kg", stock: 1000, minimum: 0, multiple: 1000, wantErr: true},
		{name: "negative minimum", unit: "kg", stock: 1000, minimum: -1000, multiple: 1000, wantErr: true},
		{name: "minimum overflow", unit: "kg", stock: 1000, minimum: overflow, multiple: 1, wantErr: true},
		{name: "zero multiple", unit: "kg", stock: 1000, minimum: 1000, multiple: 0, wantErr: true},
		{name: "negative multiple", unit: "kg", stock: 1000, minimum: 1000, multiple: -1000, wantErr: true},
		{name: "multiple overflow", unit: "kg", stock: 1000, minimum: 1000, multiple: overflow, wantErr: true},
		{name: "minimum not multiple", unit: "kg", stock: 1000, minimum: 1000, multiple: 300, wantErr: true},
		{name: "fractional stock pieces", unit: "pcs", stock: 1500, minimum: 1000, multiple: 1000, wantErr: true},
		{name: "fractional minimum pieces", unit: "pcs", stock: 1000, minimum: 1500, multiple: 500, wantErr: true},
		{name: "fractional multiple pieces", unit: "pcs", stock: 1000, minimum: 1000, multiple: 500, wantErr: true},
		{name: "fractional package pieces", unit: "pcs", stock: 1000, minimum: 1000, multiple: 1000, pack: &pack250, wantErr: true},
		{name: "zero package", unit: "kg", stock: 1000, minimum: 1000, multiple: 1000, pack: &zero, wantErr: true},
		{name: "negative package", unit: "kg", stock: 1000, minimum: 1000, multiple: 1000, pack: &negative, wantErr: true},
		{name: "package overflow", unit: "kg", stock: 1000, minimum: 1000, multiple: 1000, pack: &overflow, wantErr: true},
		{name: "stock not packaged", unit: "kg", stock: 1001, minimum: 1000, multiple: 1000, pack: &pack250, wantErr: true},
		{name: "minimum not packaged", unit: "kg", stock: 2000, minimum: 1200, multiple: 400, pack: &pack250, wantErr: true},
		{name: "multiple not packaged", unit: "kg", stock: 2000, minimum: 1000, multiple: 200, pack: &pack250, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := ValidateQuantities(
				tt.unit,
				tt.stock,
				tt.minimum,
				tt.multiple,
				tt.pack,
			)
			if (err != nil) != tt.wantErr {
				t.Errorf("ValidateQuantities() error = %v, want error %v", err, tt.wantErr)
			}
		})
	}
}
