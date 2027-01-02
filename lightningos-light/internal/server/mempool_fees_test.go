package server

import (
	"context"
	"errors"
	"testing"
	"time"
)

func newTestMempoolFeeCache(clock *time.Time, fetch func(context.Context) (mempoolFeeRecommendation, error)) *mempoolFeeCache {
	return &mempoolFeeCache{fetch: fetch, now: func() time.Time { return *clock }}
}

func TestMempoolFeeCacheReusesFreshReading(t *testing.T) {
	clock := time.Unix(1_800_000_000, 0)
	calls := 0
	cache := newTestMempoolFeeCache(&clock, func(context.Context) (mempoolFeeRecommendation, error) {
		calls++
		return mempoolFeeRecommendation{FastestFee: 2, EconomyFee: 1}, nil
	})

	for i := 0; i < 5; i++ {
		fees, stale, err := cache.get(context.Background())
		if err != nil || stale || fees.FastestFee != 2 {
			t.Fatalf("call %d: got %+v stale=%v err=%v", i, fees, stale, err)
		}
		clock = clock.Add(10 * time.Second)
	}
	if calls != 1 {
		t.Fatalf("expected one fetch inside the fresh window, got %d", calls)
	}

	clock = clock.Add(mempoolFeeFreshTTL)
	if _, _, err := cache.get(context.Background()); err != nil || calls != 2 {
		t.Fatalf("expected a second fetch after the fresh window, calls=%d err=%v", calls, err)
	}
}

func TestMempoolFeeCacheServesLastGoodReadingWhenSourceRefuses(t *testing.T) {
	clock := time.Unix(1_800_000_000, 0)
	calls := 0
	fail := false
	cache := newTestMempoolFeeCache(&clock, func(context.Context) (mempoolFeeRecommendation, error) {
		calls++
		if fail {
			return mempoolFeeRecommendation{}, errors.New("mempool api error: 429 Too Many Requests")
		}
		return mempoolFeeRecommendation{HourFee: 3, EconomyFee: 2}, nil
	})

	if _, _, err := cache.get(context.Background()); err != nil {
		t.Fatalf("first reading: %v", err)
	}

	fail = true
	clock = clock.Add(2 * time.Minute)
	fees, stale, err := cache.get(context.Background())
	if err != nil || !stale || fees.EconomyFee != 2 {
		t.Fatalf("refused source: got %+v stale=%v err=%v", fees, stale, err)
	}
	if calls != 2 {
		t.Fatalf("expected the refused attempt to be made, calls=%d", calls)
	}

	// Inside the retry delay the source is left alone.
	clock = clock.Add(5 * time.Second)
	if _, stale, err := cache.get(context.Background()); err != nil || !stale || calls != 2 {
		t.Fatalf("retry delay: stale=%v err=%v calls=%d", stale, err, calls)
	}

	// After it, one more attempt, and the old reading still answers.
	clock = clock.Add(mempoolFeeRetryDelay)
	if _, stale, err := cache.get(context.Background()); err != nil || !stale || calls != 3 {
		t.Fatalf("after retry delay: stale=%v err=%v calls=%d", stale, err, calls)
	}

	// Too old to be trusted: the failure is reported.
	clock = clock.Add(mempoolFeeStaleTTL)
	if _, _, err := cache.get(context.Background()); err == nil {
		t.Fatal("expected an error once the last good reading is too old")
	}

	// The source answers again: fresh reading, no stale mark.
	fail = false
	clock = clock.Add(mempoolFeeRetryDelay)
	fees, stale, err = cache.get(context.Background())
	if err != nil || stale || fees.HourFee != 3 {
		t.Fatalf("recovered source: got %+v stale=%v err=%v", fees, stale, err)
	}
}

func TestMempoolFeeCacheFailsWithoutAnyReading(t *testing.T) {
	clock := time.Unix(1_800_000_000, 0)
	cache := newTestMempoolFeeCache(&clock, func(context.Context) (mempoolFeeRecommendation, error) {
		return mempoolFeeRecommendation{}, errors.New("boom")
	})
	if _, _, err := cache.get(context.Background()); err == nil {
		t.Fatal("expected an error with no reading to fall back on")
	}
}

func TestMempoolFeeCacheRejectsEmptyAnswer(t *testing.T) {
	clock := time.Unix(1_800_000_000, 0)
	cache := newTestMempoolFeeCache(&clock, func(context.Context) (mempoolFeeRecommendation, error) {
		return mempoolFeeRecommendation{}, nil
	})
	if _, _, err := cache.get(context.Background()); !errors.Is(err, errMempoolFeeEmpty) {
		t.Fatalf("expected the empty-answer error, got %v", err)
	}
}

func TestMempoolFeeCacheIgnoresCallerCancellation(t *testing.T) {
	clock := time.Unix(1_800_000_000, 0)
	calls := 0
	cache := newTestMempoolFeeCache(&clock, func(ctx context.Context) (mempoolFeeRecommendation, error) {
		calls++
		if err := ctx.Err(); err != nil {
			return mempoolFeeRecommendation{}, err
		}
		return mempoolFeeRecommendation{FastestFee: 4}, nil
	})

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := cache.get(ctx); err == nil {
		t.Fatal("expected the cancelled call to fail")
	}
	// The next caller is not held back by the retry delay.
	fees, _, err := cache.get(context.Background())
	if err != nil || fees.FastestFee != 4 || calls != 2 {
		t.Fatalf("after a cancelled caller: got %+v err=%v calls=%d", fees, err, calls)
	}
}
