package web

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"charm.land/log/v2"
	"github.com/golang-jwt/jwt/v5"
	"github.com/wyrd-company/gelato/pkg/backend"
	"github.com/wyrd-company/gelato/pkg/config"
	"github.com/wyrd-company/gelato/pkg/proto"
	"github.com/wyrd-company/gelato/pkg/utils"
)

// authenticate authenticates the user from the request. repo is the
// requested repository's name, which a bearer token's audience must name.
func authenticate(r *http.Request, repo string) (proto.User, error) {
	user, _, err := authenticateFor(r, &repo)
	return user, err
}

// authenticateCaller authenticates the user from the request without a
// repository. For a bearer token it also returns the token's audience, the
// repositories it may be used for, with scoped set; the caller checks every
// repository it acts on against it.
func authenticateCaller(r *http.Request) (user proto.User, audience []string, scoped bool, err error) {
	user, audience, err = authenticateFor(r, nil)
	return user, audience, audience != nil, err
}

// authenticateFor authenticates the user from the request. When repo is not
// nil, a bearer token's audience must name it. A bearer token that is valid
// but names no account leaves the caller anonymous, and still limits them to
// the repositories its audience names, which are returned with it.
func authenticateFor(r *http.Request, repo *string) (proto.User, []string, error) {
	// Prefer the Authorization header
	user, audience, err := parseAuthHdr(r, repo)
	if errors.Is(err, ErrInvalidHeader) || errors.Is(err, proto.ErrUserNotFound) || (err == nil && user == nil) {
		return nil, audience, proto.ErrUserNotFound
	}

	return user, audience, err
}

// ErrInvalidPassword is returned when the password is invalid.
var ErrInvalidPassword = errors.New("invalid password")

func parseUsernamePassword(ctx context.Context, username, password string) (proto.User, error) {
	if username == "" {
		return nil, proto.ErrUserNotFound
	}
	be := backend.FromContext(ctx)
	token, invalid := username, ErrInvalidToken
	if password != "" {
		user, err := lookupAuthUser(ctx, be, username)
		if err != nil && !errors.Is(err, proto.ErrUserNotFound) {
			return nil, err
		}
		if user != nil && backend.VerifyPassword(password, user.Password()) {
			return user, nil
		}
		// Try to authenticate using access token as the password
		token, invalid = password, ErrInvalidPassword
	}
	user, err := be.UserByAccessToken(ctx, token)
	if errors.Is(err, proto.ErrUserNotFound) || errors.Is(err, proto.ErrTokenExpired) {
		return nil, invalid
	}
	return user, err
}

func lookupAuthUser(ctx context.Context, be *backend.Backend, username string) (proto.User, error) {
	// A malformed username cannot name an account, but Basic authentication
	// can still use a token as its password.
	if utils.ValidateUsername(strings.ToLower(username)) != nil {
		return nil, proto.ErrUserNotFound
	}
	return be.User(ctx, username)
}

// ErrInvalidHeader is returned when the authorization header is invalid.
var ErrInvalidHeader = errors.New("invalid authorization header")

// parseAuthHdr authenticates the user from the Authorization header. For a
// bearer token it also returns the token's audience, never nil, also when
// the token names no account, and when repo is not nil it refuses a token
// whose audience does not name it.
func parseAuthHdr(r *http.Request, repo *string) (proto.User, []string, error) {
	// Check for auth header
	header := r.Header.Get("Authorization")
	if header == "" {
		return nil, nil, ErrInvalidHeader
	}

	ctx := r.Context()
	logger := log.FromContext(ctx).WithPrefix("http.auth")
	be := backend.FromContext(ctx)

	logger.Debug("authorization auth header", "header", header)

	parts := strings.SplitN(header, " ", 2)
	if len(parts) != 2 {
		return nil, nil, ErrInvalidHeader
	}

	switch strings.ToLower(parts[0]) {
	case "token":
		user, err := be.UserByAccessToken(ctx, parts[1])
		if errors.Is(err, proto.ErrTokenExpired) {
			return nil, nil, ErrInvalidToken
		}
		if err != nil {
			logger.Error("failed to get user", "err", err)
			return nil, nil, err
		}

		return user, nil, nil
	case "bearer":
		claims, err := parseJWT(ctx, parts[1])
		if err != nil {
			return nil, nil, err
		}

		// The audience is checked against the requested name, not a
		// repository looked up by it, so that the answer is the same
		// whether or not the repository exists.
		audience := []string(claims.Audience)
		if audience == nil {
			audience = []string{}
		}
		if repo != nil && !slices.Contains(audience, *repo) {
			logger.Error("jwt audience does not name the repository", "repo", *repo)
			return nil, nil, ErrInvalidToken
		}

		// Find the user. A token whose subject is not an account, such
		// as one issued to a certificate identity, keeps its audience.
		parts := strings.SplitN(claims.Subject, "#", 2)
		if len(parts) != 2 {
			logger.Error("invalid jwt subject", "subject", claims.Subject)
			return nil, audience, proto.ErrUserNotFound
		}

		user, err := lookupAuthUser(ctx, be, parts[0])
		if err != nil {
			logger.Error("failed to get user", "err", err)
			return nil, audience, err
		}

		expectedSubject := fmt.Sprintf("%s#%d", user.Username(), user.ID())
		if expectedSubject != claims.Subject {
			logger.Error("invalid jwt subject", "subject", claims.Subject, "expected", expectedSubject)
			return nil, audience, proto.ErrUserNotFound
		}

		return user, audience, nil
	default:
		username, password, ok := r.BasicAuth()
		if !ok {
			return nil, nil, ErrInvalidHeader
		}

		user, err := parseUsernamePassword(ctx, username, password)
		return user, nil, err
	}
}

// ErrInvalidToken is returned when a token is invalid.
var ErrInvalidToken = errors.New("invalid token")

// parseJWT validates a bearer token: its signature, issuer and time. Its
// audience, the repositories it is for, is checked by the callers.
func parseJWT(ctx context.Context, bearer string) (*jwt.RegisteredClaims, error) {
	cfg := config.FromContext(ctx)
	logger := log.FromContext(ctx).WithPrefix("http.auth")
	kp, err := config.KeyPair(cfg)
	if err != nil {
		return nil, err
	}

	token, err := jwt.ParseWithClaims(bearer, &jwt.RegisteredClaims{}, func(t *jwt.Token) (interface{}, error) {
		if _, ok := t.Method.(*jwt.SigningMethodEd25519); !ok {
			return nil, errors.New("invalid signing method")
		}

		return kp.CryptoPublicKey(), nil
	},
		jwt.WithIssuer(cfg.HTTP.PublicURL),
		jwt.WithIssuedAt(),
	)
	if err != nil {
		logger.Error("failed to parse jwt", "err", err)
		return nil, ErrInvalidToken
	}

	claims, ok := token.Claims.(*jwt.RegisteredClaims)
	if !token.Valid || !ok {
		return nil, ErrInvalidToken
	}

	return claims, nil
}
