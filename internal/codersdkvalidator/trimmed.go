package codersdkvalidator

import (
	"errors"
	"strings"

	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
)

var errNotTrimmed = errors.New("value must not start or end with whitespace")

func checkTrimmed(s string) error {
	if strings.TrimSpace(s) != s {
		return errNotTrimmed
	}
	return nil
}

func Trimmed() validator.String {
	return validatorFromFunc(checkTrimmed, errNotTrimmed.Error())
}
