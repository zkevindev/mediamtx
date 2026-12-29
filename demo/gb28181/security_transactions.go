//go:build gb35114

package main

import (
	"context"
	"errors"

	"github.com/emiago/sipgo"
	"github.com/emiago/sipgo/sip"
)

// Each dialog retains the parent device ID, even when its target is a
// channel. sipgo invokes TxRequester after building the final dialog headers.
func (s *gbSecurity) client(id string, ua *sipgo.DialogUA) *sipgo.DialogUA {
	dialog := *ua
	client := *ua.Client
	client.TxRequester = &signedRequester{s, id, client.UserAgent}
	dialog.Client = &client
	return &dialog
}

type signedRequester struct {
	security *gbSecurity
	id       string
	ua       *sipgo.UserAgent
}

func (r *signedRequester) Request(ctx context.Context, req *sip.Request) (sip.ClientTransaction, error) {
	if err := r.security.sign(r.id, req); err != nil {
		return nil, err
	}
	if req.IsAck() {
		return nil, r.ua.TransportLayer().WriteMsg(req)
	}
	tx, err := r.ua.TransactionLayer().Request(ctx, req)
	if err != nil {
		return nil, err
	}
	t := &verifiedTx{ClientTransaction: tx, responses: make(chan *sip.Response), done: make(chan struct{})}
	go t.forward(ctx, r, req)
	return t, nil
}

// Filter final responses before sipgo can confirm an INVITE, change playback
// state or accept a BYE. A reliable transaction can end immediately after it
// delivers the response, so forward it before exposing completion to sipgo.
type verifiedTx struct {
	sip.ClientTransaction
	responses chan *sip.Response
	done      chan struct{}
	err       error
	accepted  string
}

func (t *verifiedTx) Responses() <-chan *sip.Response { return t.responses }
func (t *verifiedTx) Done() <-chan struct{}           { return t.done }

func (t *verifiedTx) Err() error {
	select {
	case <-t.done:
		return t.err
	default:
		return nil
	}
}

// sipgo installs this callback after WaitAnswer returns. Only an identical,
// previously authenticated 2xx retransmission may trigger another ACK.
func (t *verifiedTx) OnRetransmission(f sip.FnTxResponse) bool {
	return t.ClientTransaction.OnRetransmission(func(res *sip.Response) {
		if res.String() == t.accepted {
			f(res)
		}
	})
}

func (t *verifiedTx) forward(ctx context.Context, r *signedRequester, req *sip.Request) {
	defer close(t.done)
	tx := t.ClientTransaction
	for {
		select {
		case <-ctx.Done():
			t.err = ctx.Err()
			return
		case <-tx.Done():
			t.err = tx.Err()
			return
		case res := <-tx.Responses():
			if !res.IsProvisional() {
				if !matchesResponse(req, res) || !r.security.verify(r.id, res) {
					t.err = errors.New("invalid GB 35114 SIP response authentication")
					tx.Terminate()
					return
				}
				if req.IsInvite() && res.IsSuccess() {
					t.accepted = res.String()
				}
			}
			select {
			case t.responses <- res:
			case <-ctx.Done():
				t.err = ctx.Err()
				return
			}
		}
	}
}

func matchesResponse(req *sip.Request, res *sip.Response) bool {
	return res.Source() == req.Destination() && res.Transport() == req.Transport() &&
		res.CSeq() != nil && res.CSeq().SeqNo == req.CSeq().SeqNo && res.CSeq().MethodName == req.Method &&
		res.CallID() != nil && res.CallID().Value() == req.CallID().Value() &&
		res.From() != nil && res.From().Value() == req.From().Value() &&
		res.To() != nil && res.To().Address.String() == req.To().Address.String() &&
		(!req.To().Params.Has("tag") || res.To().Value() == req.To().Value())
}
