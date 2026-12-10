package compose

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
)

func TestAskers_TakeReturnsEveryHookThatAskedOnce(t *testing.T) {
	t.Parallel()

	var asked askers

	run, other := uuid.New(), uuid.New()
	ci, nightly := uuid.New(), uuid.New()
	now := time.Now()

	asked.add(run, ci, "CI", now)
	asked.add(run, nightly, "Nightly", now)
	// The same hook called twice asked once.
	asked.add(run, ci, "CI", now)
	asked.add(other, ci, "CI", now)

	assert.Equal(t, map[uuid.UUID]string{ci: "CI", nightly: "Nightly"}, asked.take(run))
	assert.Empty(t, asked.take(run), "taking forgets")
	assert.Equal(t, map[uuid.UUID]string{ci: "CI"}, asked.take(other))
}

func TestAskers_TakeOfARunNobodyAskedForIsEmptyNotNil(t *testing.T) {
	t.Parallel()

	var asked askers

	hooks := asked.take(uuid.New())
	assert.NotNil(t, hooks)
	assert.Empty(t, hooks)
}

func TestAskers_ForgetDropsOnlyWhatWasKeptTooLong(t *testing.T) {
	t.Parallel()

	var asked askers

	old, fresh := uuid.New(), uuid.New()
	hook := uuid.New()
	now := time.Now()

	asked.add(old, hook, "CI", now.Add(-askersKept))
	asked.add(fresh, hook, "CI", now.Add(-askersKept+time.Minute))

	asked.forget(now)

	assert.Empty(t, asked.take(old))
	assert.Len(t, asked.take(fresh), 1)
}
