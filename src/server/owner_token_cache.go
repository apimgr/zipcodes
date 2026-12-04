package server

import (
	"context"
	"time"

	"github.com/apimgr/zipcodes/src/database"
)

const ownerTokenLookupTTL = 30 * time.Second

type cachedOwnerToken struct {
	ID          string     `json:"id"`
	OwnerID     string     `json:"owner_id"`
	Kind        string     `json:"kind"`
	Scope       string     `json:"scope"`
	ExpiresAt   *time.Time `json:"expires_at"`
	RevokedAt   *time.Time `json:"revoked_at"`
	TokenPrefix string     `json:"token_prefix"`
	TokenLast4  string     `json:"token_last4"`
}

func cachedToken(token *database.APIToken) cachedOwnerToken {
	return cachedOwnerToken{
		ID: token.ID, OwnerID: token.OwnerID, Kind: token.Kind, Scope: token.Scope,
		ExpiresAt: token.ExpiresAt, RevokedAt: token.RevokedAt,
		TokenPrefix: token.TokenPrefix, TokenLast4: token.TokenLast4,
	}
}

func (token cachedOwnerToken) databaseToken() *database.APIToken {
	return &database.APIToken{
		ID: token.ID, OwnerID: token.OwnerID, Kind: token.Kind, Scope: token.Scope,
		ExpiresAt: token.ExpiresAt, RevokedAt: token.RevokedAt,
		TokenPrefix: token.TokenPrefix, TokenLast4: token.TokenLast4,
	}
}

func ownerTokenCacheKey(hash string) string { return "v1:owner-token:" + hash }

func (s *Server) lookupOwnerToken(ctx context.Context, hash string) (*database.APIToken, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if s.ownerTokenCache != nil {
		var value cachedOwnerToken
		if err := s.ownerTokenCache.Get(ctx, ownerTokenCacheKey(hash), &value); err == nil {
			token := value.databaseToken()
			token.TokenHash = hash
			if token.ActiveAt(time.Now()) {
				return token, nil
			}
			_ = s.ownerTokenCache.Delete(ctx, ownerTokenCacheKey(hash))
		}
	}
	token, err := s.db.APITokenByHash(hash)
	if err != nil {
		return nil, err
	}
	if token.ActiveAt(time.Now()) && s.ownerTokenCache != nil && ctx.Err() == nil {
		_ = s.ownerTokenCache.Set(ctx, ownerTokenCacheKey(hash), cachedToken(token), ownerTokenLookupTTL)
	}
	return token, nil
}

func (s *Server) invalidateOwnerTokenCache(ctx context.Context, hash string) {
	if s.ownerTokenCache == nil || hash == "" {
		return
	}
	if ctx == nil || ctx.Err() != nil {
		ctx = context.Background()
	}
	deleteCtx, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	_ = s.ownerTokenCache.Delete(deleteCtx, ownerTokenCacheKey(hash))
}
