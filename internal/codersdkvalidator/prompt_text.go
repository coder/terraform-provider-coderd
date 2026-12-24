package codersdkvalidator

import (
	"errors"

	"github.com/coder/coder/v2/codersdk"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
)

var errBlankPromptText = errors.New("value must contain visible text")

func checkPromptText(s string) error {
	if codersdk.SanitizePromptText(s) == "" {
		return errBlankPromptText
	}
	return nil
}

func PromptText() validator.String {
	return validatorFromFunc(checkPromptText, errBlankPromptText.Error())
}
