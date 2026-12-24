package codersdkvalidator

import (
	"github.com/coder/coder/v2/codersdk"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
)

// checkOAuth2RedirectURI runs both checks that Coder runs on a redirect URI
// of an application that an admin registers.
func checkOAuth2RedirectURI(uri string) error {
	if err := codersdk.ValidateRedirectURIShape(uri); err != nil {
		return err
	}
	return codersdk.ValidateRedirectURI(uri, codersdk.OAuth2ClientTypeConfidential)
}

func OAuth2RedirectURI() validator.String {
	return validatorFromFunc(checkOAuth2RedirectURI, "value must be a valid redirect URI")
}
