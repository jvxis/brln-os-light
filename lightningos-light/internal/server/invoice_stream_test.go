package server

import (
	"context"
	"errors"
	"io"
	"testing"
	"testing/synctest"
	"time"

	"google.golang.org/grpc"
	"lightningos-light/lnrpc"
)

type silentInvoiceClient struct {
	*invoiceCursorClient
	backlog   []*lnrpc.Invoice
	transient bool
}

func (c *silentInvoiceClient) ListInvoices(ctx context.Context, req *lnrpc.ListInvoiceRequest, opts ...grpc.CallOption) (*lnrpc.ListInvoiceResponse, error) {
	if c.transient && c.lists >= 2 {
		c.page = nil
	}
	return c.invoiceCursorClient.ListInvoices(ctx, req, opts...)
}

func (c *silentInvoiceClient) SubscribeInvoices(ctx context.Context, req *lnrpc.InvoiceSubscription, opts ...grpc.CallOption) (lnrpc.Lightning_SubscribeInvoicesClient, error) {
	if c.backlog == nil {
		return c.invoiceCursorClient.SubscribeInvoices(ctx, req, opts...)
	}
	c.subscribed = req.SettleIndex
	c.page = c.backlog
	c.backlog = nil
	return &silentInvoiceStream{ctx: ctx}, nil
}

type silentInvoiceStream struct {
	lnrpc.Lightning_SubscribeInvoicesClient
	ctx context.Context
}

func (s *silentInvoiceStream) Recv() (*lnrpc.Invoice, error) {
	<-s.ctx.Done()
	return nil, s.ctx.Err()
}

func TestInvoiceCursorSilentStream(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		anchor := cursorInvoice(957, 39401, 1000, 1)
		durable := (invoiceCheckpoint{}).advance(anchor, false)
		var backlog []*lnrpc.Invoice
		for i := uint64(958); i <= 970; i++ {
			backlog = append(backlog, cursorInvoice(i, 39000+i, 1000+int64(i), byte(i)))
		}
		client := &silentInvoiceClient{invoiceCursorClient: &invoiceCursorClient{page: []*lnrpc.Invoice{anchor}}, backlog: backlog}
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		processed := 0
		follow := func() error {
			return followSettledInvoices(ctx, client, durable,
				func(_ context.Context, c invoiceCheckpoint) error { durable = c; return nil },
				func(_ context.Context, inv *lnrpc.Invoice, historical bool) error {
					if historical || inv.SettleIndex != uint64(958+processed) {
						t.Fatalf("unexpected settlement %d historical=%v", inv.SettleIndex, historical)
					}
					processed++
					return nil
				}, t.Logf)
		}
		err := follow()
		if ctx.Err() != nil || err == nil || durable.Index != 957 || processed != 0 || client.lists < 3 {
			t.Fatalf("silent stream did not recover safely: err=%v parent=%v index=%d processed=%d lists=%d", err, ctx.Err(), durable.Index, processed, client.lists)
		}
		// Both callers retry from durable storage. Only the stream may supply ordered replay.
		client.live = append([]*lnrpc.Invoice{anchor}, backlog...)
		client.live = append(client.live, backlog[12])
		if err := follow(); !errors.Is(err, io.EOF) || client.subscribed != 957 || durable.Index != 970 || processed != 13 {
			t.Fatalf("replay err=%v from=%d index=%d processed=%d", err, client.subscribed, durable.Index, processed)
		}
	})
}

func TestInvoiceCursorIdleStream(t *testing.T) {
	for _, mode := range []string{"idle", "old epoch", "transient lag", "no replay anchor"} {
		t.Run(mode, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				anchor := cursorInvoice(957, 39401, 1000, 1)
				checkpoint := (invoiceCheckpoint{EpochAfter: 900}).advance(anchor, false)
				page := []*lnrpc.Invoice{anchor}
				switch mode {
				case "old epoch":
					page = append(page, cursorInvoice(31000, 39000, 899, 2))
				case "transient lag":
					page = append(page, cursorInvoice(958, 39402, 1001, 3))
				case "no replay anchor":
					checkpoint = invoiceCheckpoint{}
				}
				client := &silentInvoiceClient{invoiceCursorClient: &invoiceCursorClient{}, backlog: page}
				ctx, cancel := context.WithTimeout(context.Background(), 11*time.Minute)
				defer cancel()
				if mode == "transient lag" {
					client.transient = true
				}
				unexpected := errors.New("unexpected processing")
				err := followSettledInvoices(ctx, client, checkpoint,
					func(context.Context, invoiceCheckpoint) error { return unexpected },
					func(context.Context, *lnrpc.Invoice, bool) error { return unexpected }, t.Logf)
				if !errors.Is(err, context.DeadlineExceeded) || ctx.Err() == nil {
					t.Fatalf("unnecessary reconnect: %v", err)
				}
			})
		})
	}
}
