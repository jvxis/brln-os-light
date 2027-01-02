package server

import (
	"context"
	"errors"
	"log"
	"sync"
	"time"
)

// One reading of the recommended on-chain fee for the whole app.
//
// Every screen and job that needs the fee used to call mempool.space on its
// own. On a busy node that adds up to enough requests for mempool.space to
// answer 429, and then each caller failed alone: the dashboard kept showing
// its cached value while Insights, computed at that moment, said the chain fee
// was unavailable. Callers now share one cached reading.
const (
	mempoolFeeRecommendedURL = "https://mempool.space/api/v1/fees/recommended"
	// How long a reading is reused without asking again.
	mempoolFeeFreshTTL = 60 * time.Second
	// How long the last good reading still answers when the source refuses.
	mempoolFeeStaleTTL = 30 * time.Minute
	// After a failure, wait this long before asking again.
	mempoolFeeRetryDelay = 20 * time.Second
	mempoolFeeLogEvery   = 10 * time.Minute
)

var errMempoolFeeEmpty = errors.New("mempool fee recommendation is empty")

type mempoolFeeCache struct {
	mu        sync.Mutex
	fetch     func(ctx context.Context) (mempoolFeeRecommendation, error)
	now       func() time.Time
	value     mempoolFeeRecommendation
	fetchedAt time.Time
	hasValue  bool
	lastErr   error
	failedAt  time.Time
	loggedAt  time.Time
}

var sharedMempoolFeeCache = &mempoolFeeCache{fetch: fetchMempoolFeeRecommendation, now: time.Now}

func fetchMempoolFeeRecommendation(ctx context.Context) (mempoolFeeRecommendation, error) {
	var fees mempoolFeeRecommendation
	if err := fetchMempoolJSON(ctx, mempoolFeeRecommendedURL, &fees); err != nil {
		return mempoolFeeRecommendation{}, err
	}
	return fees, nil
}

func mempoolFeeRecommendationUsable(fees mempoolFeeRecommendation) bool {
	return fees.FastestFee > 0 || fees.HalfHourFee > 0 || fees.HourFee > 0 || fees.EconomyFee > 0 || fees.MinimumFee > 0
}

// get returns the fee recommendation, whether it is an older reading served
// because the source failed, and an error only when there is nothing to serve.
func (c *mempoolFeeCache) get(ctx context.Context) (mempoolFeeRecommendation, bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	now := c.now()
	if c.hasValue && now.Sub(c.fetchedAt) < mempoolFeeFreshTTL {
		return c.value, false, nil
	}
	if c.lastErr != nil && now.Sub(c.failedAt) < mempoolFeeRetryDelay {
		return c.staleOrError(now, c.lastErr)
	}

	fees, err := c.fetch(ctx)
	if err == nil && !mempoolFeeRecommendationUsable(fees) {
		err = errMempoolFeeEmpty
	}
	now = c.now()
	if err != nil {
		// A caller that gave up is not evidence that the source is failing.
		if ctx.Err() == nil || errors.Is(ctx.Err(), context.DeadlineExceeded) {
			c.lastErr = err
			c.failedAt = now
			if now.Sub(c.loggedAt) >= mempoolFeeLogEvery {
				c.loggedAt = now
				log.Printf("mempool fees: recommendation fetch failed: %v", truncateMempoolFeeError(err))
			}
		}
		return c.staleOrError(now, err)
	}
	c.value = fees
	c.fetchedAt = now
	c.hasValue = true
	c.lastErr = nil
	return fees, false, nil
}

func (c *mempoolFeeCache) staleOrError(now time.Time, err error) (mempoolFeeRecommendation, bool, error) {
	if c.hasValue && now.Sub(c.fetchedAt) < mempoolFeeStaleTTL {
		return c.value, true, nil
	}
	return mempoolFeeRecommendation{}, false, err
}

func truncateMempoolFeeError(err error) string {
	msg := err.Error()
	if len(msg) > 160 {
		return msg[:160]
	}
	return msg
}

// loadMempoolFeeRecommendation is what callers use: the shared reading, or an
// error when the source is failing and there is no recent reading to fall
// back on.
func loadMempoolFeeRecommendation(ctx context.Context) (mempoolFeeRecommendation, error) {
	fees, _, err := sharedMempoolFeeCache.get(ctx)
	return fees, err
}
