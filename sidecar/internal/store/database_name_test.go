package store

import (
	"errors"
	"strings"
	"testing"
)

// A database the dashboard cannot select (every ?database= read accepts
// only letters, digits, '_', '-' and '.') must not be created or renamed.
func TestValidateInput_NameMustBeSelectable(t *testing.T) {
	for _, name := range []string{"orders prod", "Orders (EU)", "orders/eu", "ordérs"} {
		input := validInput()
		input.Name = name
		for _, create := range []bool{true, false} {
			err := validateInput(input, create)
			if !errors.Is(err, ErrValidation) || !strings.Contains(err.Error(), "letters, digits") {
				t.Errorf("name %q create=%v: err = %v, want ErrValidation naming the rule",
					name, create, err)
			}
		}
	}
	input := validInput()
	input.Name = "Orders.EU-1_x"
	if err := validateInput(input, true); err != nil {
		t.Errorf("valid name refused: %v", err)
	}
}
