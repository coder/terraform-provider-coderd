package codersdkvalidator

import (
	"github.com/coder/coder/v2/codersdk"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
)

func OAuth2AppName() validator.String {
	return validatorFromFunc(codersdk.OAuth2AppNameValid, "value must be a valid OAuth2 application name")
}
