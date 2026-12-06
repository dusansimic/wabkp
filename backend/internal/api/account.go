package api

import (
	"context"
	"errors"
	"log/slog"

	connect "connectrpc.com/connect/v2"
	"google.golang.org/protobuf/types/known/timestamppb"

	wabkpv1 "github.com/dusansimic/wabkp/backend/gen/wabkp/v1"
	"github.com/dusansimic/wabkp/backend/gen/wabkp/v1/wabkpv1connect"
	"github.com/dusansimic/wabkp/backend/internal/wa"
)

// AccountManager is the part of wa.Manager that AccountService uses.
type AccountManager interface {
	StartPairing(ctx context.Context) (*wa.Pairing, error)
	RequestPairCode(ctx context.Context, pairingID, phone string) (string, error)
	Reconnect(ctx context.Context, id int64) (wa.Account, error)
	Unlink(ctx context.Context, id int64) (wa.Account, error)
	Delete(ctx context.Context, id int64, deleteData bool) error
}

// AccountService implements wabkp.v1.AccountService.
type AccountService struct {
	wabkpv1connect.UnimplementedAccountServiceHandler
	Manager  AccountManager
	Accounts wa.AccountStore
	Log      *slog.Logger
}

var _ wabkpv1connect.AccountServiceHandler = AccountService{}

var statusProto = map[wa.Status]wabkpv1.AccountStatus{
	wa.StatusPairing:      wabkpv1.AccountStatus_ACCOUNT_STATUS_PAIRING,
	wa.StatusConnected:    wabkpv1.AccountStatus_ACCOUNT_STATUS_CONNECTED,
	wa.StatusDisconnected: wabkpv1.AccountStatus_ACCOUNT_STATUS_DISCONNECTED,
	wa.StatusUnlinked:     wabkpv1.AccountStatus_ACCOUNT_STATUS_UNLINKED,
	wa.StatusBanned:       wabkpv1.AccountStatus_ACCOUNT_STATUS_BANNED,
}

func accountProto(a wa.Account) *wabkpv1.Account {
	out := &wabkpv1.Account{
		Id:              a.ID,
		Jid:             a.JID,
		Lid:             a.LID,
		PushName:        a.PushName,
		Status:          statusProto[a.Status],
		StatusDetail:    a.StatusDetail,
		HistoryProgress: int32(a.HistoryProgress),
		CreatedAt:       timestamppb.New(a.CreatedAt),
	}
	if a.LastConnectedAt != nil {
		out.LastConnectedAt = timestamppb.New(*a.LastConnectedAt)
	}
	if a.BannedUntil != nil {
		out.BannedUntil = timestamppb.New(*a.BannedUntil)
	}
	return out
}

// accountErr maps errors of the wa package to Connect errors.
func accountErr(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, wa.ErrAccountNotFound), errors.Is(err, wa.ErrPairingNotFound):
		return connect.NewError(connect.CodeNotFound, err.Error())
	case errors.Is(err, wa.ErrPairingInProgress), errors.Is(err, wa.ErrNotLinked):
		return connect.NewError(connect.CodeFailedPrecondition, err.Error())
	case errors.Is(err, wa.ErrInvalidPhone):
		return connect.NewError(connect.CodeInvalidArgument, "invalid phone number: use the international format with country code, for example +49 151 1234 5678")
	case errors.Is(err, wa.ErrNotStarted):
		return connect.NewError(connect.CodeUnavailable, err.Error())
	case errors.Is(err, wa.ErrConnectFailed):
		return connect.NewError(connect.CodeUnavailable, "cannot connect to WhatsApp, try again later").WithCause(err)
	case errors.Is(err, wa.ErrUnlinkFailed):
		return connect.NewError(connect.CodeUnavailable, "WhatsApp did not accept the unlink request. Reconnect the account first, or delete it.").WithCause(err)
	}
	return internalErr(err)
}

// ListAccounts returns all accounts.
func (s AccountService) ListAccounts(ctx context.Context, _ *wabkpv1.ListAccountsRequest) (*wabkpv1.ListAccountsResponse, error) {
	list, err := s.Accounts.List(ctx)
	if err != nil {
		return nil, internalErr(err)
	}
	out := &wabkpv1.ListAccountsResponse{Accounts: make([]*wabkpv1.Account, len(list))}
	for i, a := range list {
		out.Accounts[i] = accountProto(a)
	}
	return out, nil
}

// GetAccount returns one account.
func (s AccountService) GetAccount(ctx context.Context, req *wabkpv1.GetAccountRequest) (*wabkpv1.GetAccountResponse, error) {
	a, err := s.Accounts.Get(ctx, req.GetId())
	if err != nil {
		return nil, accountErr(err)
	}
	return &wabkpv1.GetAccountResponse{Account: accountProto(a)}, nil
}

// StartPairing streams the events of a new pairing until it ends or the
// client closes the stream. Closing the stream cancels the pairing.
func (s AccountService) StartPairing(ctx context.Context, _ *wabkpv1.StartPairingRequest, stream wabkpv1connect.AccountServiceStartPairingServerStream) error {
	p, err := s.Manager.StartPairing(ctx)
	if err != nil {
		return accountErr(err)
	}
	defer p.Cancel()

	if err := stream.Send(&wabkpv1.StartPairingResponse{
		Event: &wabkpv1.StartPairingResponse_Started{Started: &wabkpv1.PairingStarted{PairingId: p.ID}},
	}); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case ev, ok := <-p.Events():
			if !ok {
				return nil
			}
			if err := stream.Send(pairingEventProto(ev)); err != nil {
				return err
			}
		}
	}
}

func pairingEventProto(ev wa.PairingEvent) *wabkpv1.StartPairingResponse {
	out := &wabkpv1.StartPairingResponse{}
	switch e := ev.(type) {
	case wa.QRCodeEvent:
		out.Event = &wabkpv1.StartPairingResponse_QrCode{QrCode: &wabkpv1.QrCode{
			Code: e.Code, ExpiresInSeconds: int32(e.ExpiresIn.Seconds()),
		}}
	case wa.PairCodeEvent:
		out.Event = &wabkpv1.StartPairingResponse_PairCode{PairCode: &wabkpv1.PairCode{Code: e.Code}}
	case wa.PairedEvent:
		out.Event = &wabkpv1.StartPairingResponse_Paired{Paired: &wabkpv1.Paired{Account: accountProto(e.Account)}}
	case wa.ExpiredEvent:
		out.Event = &wabkpv1.StartPairingResponse_Expired{Expired: &wabkpv1.PairingExpired{}}
	case wa.UnsupportedEvent:
		out.Event = &wabkpv1.StartPairingResponse_Unsupported{Unsupported: &wabkpv1.PairingUnsupported{Reason: e.Reason}}
	case wa.ErrorEvent:
		out.Event = &wabkpv1.StartPairingResponse_Error{Error: &wabkpv1.PairingError{Message: e.Message}}
	}
	return out
}

// RequestPairCode returns a pair code for a running pairing.
func (s AccountService) RequestPairCode(ctx context.Context, req *wabkpv1.RequestPairCodeRequest) (*wabkpv1.RequestPairCodeResponse, error) {
	code, err := s.Manager.RequestPairCode(ctx, req.GetPairingId(), req.GetPhone())
	if err != nil {
		return nil, accountErr(err)
	}
	return &wabkpv1.RequestPairCodeResponse{Code: code}, nil
}

// Reconnect connects an account again.
func (s AccountService) Reconnect(ctx context.Context, req *wabkpv1.ReconnectRequest) (*wabkpv1.ReconnectResponse, error) {
	a, err := s.Manager.Reconnect(ctx, req.GetId())
	if err != nil {
		return nil, accountErr(err)
	}
	return &wabkpv1.ReconnectResponse{Account: accountProto(a)}, nil
}

// Unlink removes the device from the phone. Data stays.
func (s AccountService) Unlink(ctx context.Context, req *wabkpv1.UnlinkRequest) (*wabkpv1.UnlinkResponse, error) {
	a, err := s.Manager.Unlink(ctx, req.GetId())
	if err != nil {
		return nil, accountErr(err)
	}
	return &wabkpv1.UnlinkResponse{Account: accountProto(a)}, nil
}

// DeleteAccount removes the account and its device keys.
func (s AccountService) DeleteAccount(ctx context.Context, req *wabkpv1.DeleteAccountRequest) (*wabkpv1.DeleteAccountResponse, error) {
	if err := s.Manager.Delete(ctx, req.GetId(), req.GetDeleteData()); err != nil {
		return nil, accountErr(err)
	}
	return &wabkpv1.DeleteAccountResponse{}, nil
}
