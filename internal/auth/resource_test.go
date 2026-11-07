package auth

import (
	"context"
	"github.com/stretchr/testify/require"
	"github.com/yaretsuo/gocloudengine/internal/apperr"
	"github.com/yaretsuo/gocloudengine/internal/resource"
	"github.com/yaretsuo/gocloudengine/internal/users"
	"testing"
)

func TestPasswordOverloadDoesNotEnumerateUsers(t *testing.T) {
	p, err := resource.NewPool(1, 0)
	require.NoError(t, err)
	store := &fakeUserStore{byEmail: map[string]users.User{"known@example.com": {PasswordHash: "not parsed until slot"}}}
	s := NewService(store, nil, nil, nil, 0).WithPasswordPool(p)
	started, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- p.Do(context.Background(), func() error { close(started); <-release; return nil }) }()
	<-started
	for _, email := range []string{"known@example.com", "unknown@example.com"} {
		_, err := s.verifyPassword(t.Context(), email, "secret")
		var app *apperr.Error
		require.ErrorAs(t, err, &app)
		require.Equal(t, "resource_argon_queue", app.Code)
	}
	close(release)
	require.NoError(t, <-done)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	_, err = s.verifyPassword(ctx, "unknown@example.com", "secret")
	require.ErrorIs(t, err, context.Canceled)
}
