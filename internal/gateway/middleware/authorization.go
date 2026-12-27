package middleware

import (
	"net/http"
	"slices"

	"github.com/JiaCheng2004/Polaris/internal/apierror"
	"github.com/JiaCheng2004/Polaris/internal/config"
	"github.com/JiaCheng2004/Polaris/internal/gateway/httputil"
	"github.com/JiaCheng2004/Polaris/internal/identity"
	"github.com/gin-gonic/gin"
)

// RequireAction enforces the project-identity action model. Legacy evaluation
// auth modes retain their existing scope checks; production validation permits
// only project auth, so every production route reaches this branch.
func RequireAction(action identity.Action) gin.HandlerFunc {
	return httputil.Handle(func(c *gin.Context) error {
		auth := GetAuthContext(c)
		if auth.Mode == string(config.AuthModeProject) {
			if auth.ProjectID == "" || auth.PrincipalID == "" {
				return unauthenticated("principal_missing", "An authenticated project principal is required.")
			}
			if !auth.IsAdmin && !slices.Contains(auth.Actions, action) {
				return apierror.NewError(http.StatusForbidden, "permission_error", "action_not_allowed", "", "The project principal is not allowed to perform this action.")
			}
		}
		c.Next()
		return nil
	})
}
