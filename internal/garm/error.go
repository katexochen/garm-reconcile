// Copyright 2026 Paul Meyer
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

package garm

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	apiparams "github.com/cloudbase/garm/apiserver/params"
)

// Error is an error response of the garm API.
type Error struct {
	StatusCode int
	// Code is the short description garm gives the error, like
	// "init_required" or "Bad Request".
	Code    string
	Details string
}

func (e *Error) Error() string {
	msg := e.Code
	if msg == "" {
		msg = http.StatusText(e.StatusCode)
	}
	if e.Details != "" {
		msg += ": " + e.Details
	}
	return fmt.Sprintf("garm: %s (HTTP %d)", msg, e.StatusCode)
}

func newError(resp *http.Response) *Error {
	apiErr := &Error{StatusCode: resp.StatusCode}
	var body apiparams.APIErrorResponse
	if err := json.NewDecoder(resp.Body).Decode(&body); err == nil {
		apiErr.Code = body.Error
		apiErr.Details = body.Details
	}
	return apiErr
}

// IsNotInitialized reports whether err was returned because the controller
// has no admin user yet.
func IsNotInitialized(err error) bool {
	var apiErr *Error
	return errors.As(err, &apiErr) && apiErr.Code == apiparams.InitializationRequired.Error
}

// IsUnauthorized reports whether garm answered with HTTP 401, which it does
// when it rejects a login or the token of a request, and since v0.2.2 when
// the forge rejects the credentials garm used for the request.
func IsUnauthorized(err error) bool {
	var apiErr *Error
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusUnauthorized
}

// authenticationFailed is the code of garm's answer to a request with a
// token it does not accept. Its other answers with HTTP 401 have the code
// "Not Authorized", except for a user who is not an admin, which has none.
const authenticationFailed = "Authentication failed"

// IsTokenRejected reports whether garm rejected the token a request was
// made with, for example because it expired.
func IsTokenRejected(err error) bool {
	var apiErr *Error
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusUnauthorized && apiErr.Code == authenticationFailed
}

// IsForgeUnauthorized reports whether the forge rejected the credentials
// garm used for a request other than a login. Garm v0.2.1 answers that with
// a server error.
func IsForgeUnauthorized(err error) bool {
	return IsUnauthorized(err) && !IsTokenRejected(err)
}

// IsPermissionDenied reports whether the forge refused a request for lack
// of a permission of the credentials garm used. Garm v0.2.1 answers that
// with a server error.
func IsPermissionDenied(err error) bool {
	return isForbidden(err) && !IsRateLimited(err)
}

// IsRateLimited reports whether the forge refused a request because the
// credentials garm used exceeded a rate limit. Garm v0.2.2 answers that with
// the same HTTP 403 "Forbidden" as a missing permission, also where
// go-github refuses the request itself while a limit lasts, so only the
// details tell them apart. They end with the error of go-github, whose
// message names the rate limit, and which for a primary limit also gives
// the time until the reset, whatever the forge's message. Garm v0.2.1, and
// v0.2.2 for a forge answering HTTP 429, answer a rate limit with a server
// error.
func IsRateLimited(err error) bool {
	var apiErr *Error
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusForbidden {
		return false
	}
	details := strings.ToLower(apiErr.Details)
	return strings.Contains(details, "rate limit") || strings.Contains(details, "[rate reset in ")
}

// isForbidden reports whether garm answered with HTTP 403, which garm v0.2.2
// does when the forge refuses a request with it.
func isForbidden(err error) bool {
	var apiErr *Error
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusForbidden
}

// IsNotFound reports whether garm does not know the requested resource.
func IsNotFound(err error) bool {
	var apiErr *Error
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound
}

// IsServerError reports whether garm failed to serve a request, which
// includes failures of the forge it talks to.
func IsServerError(err error) bool {
	var apiErr *Error
	return errors.As(err, &apiErr) && apiErr.StatusCode >= http.StatusInternalServerError
}

// IsBadRequest reports whether garm rejected a request with HTTP 400, which
// includes requests that are not possible in the current state of a
// resource.
func IsBadRequest(err error) bool {
	var apiErr *Error
	return errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusBadRequest
}

// ErrNoWebhooks is returned by the webhook calls if garm does not manage
// webhooks, which is the case unless enable_webhook_management is set in its
// configuration.
var ErrNoWebhooks = errors.New("garm is not configured to manage webhooks")

// unknownRoute is the code of garm's answer to paths it does not serve. A
// resource that does not exist is a "Not Found" instead.
const unknownRoute = "Not found"

// webhookError recognizes that garm does not manage webhooks, in which case
// it does not serve the endpoints for them.
func webhookError(err error) error {
	var apiErr *Error
	if errors.As(err, &apiErr) && apiErr.StatusCode == http.StatusNotFound && apiErr.Code == unknownRoute {
		return ErrNoWebhooks
	}
	return err
}
