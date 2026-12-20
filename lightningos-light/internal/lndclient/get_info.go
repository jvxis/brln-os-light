package lndclient

import (
	"context"
	"strings"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"lightningos-light/lnrpc"
)

// GetInfoWithRetry always reads live data. During block propagation a second
// Bitcoin backend may not yet know the tip selected by the first (lnd#11851).
func GetInfoWithRetry(ctx context.Context, client lnrpc.LightningClient) (*lnrpc.GetInfoResponse, error) {
	delays := [...]time.Duration{500 * time.Millisecond, 1500 * time.Millisecond}
	for attempt := 0; ; attempt++ {
		info, err := client.GetInfo(ctx, &lnrpc.GetInfoRequest{})
		if err == nil || attempt == len(delays) {
			return info, err
		}
		st := status.Convert(err)
		if st.Code() != codes.Unknown || !strings.Contains(st.Message(), "unable to sync PoV of the wallet with current best block in the main chain: -5: Block not found") {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delays[attempt]):
		}
	}
}
