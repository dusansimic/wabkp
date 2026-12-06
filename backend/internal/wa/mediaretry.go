package wa

import (
	"errors"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waMmsRetry"
	"go.mau.fi/whatsmeow/types/events"
)

// IsMediaExpired tells if a download failed because the CDN link is gone or
// not allowed any more (HTTP 403, 404 or 410). A media retry request can bring
// a new link then.
func IsMediaExpired(err error) bool {
	return errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith403) ||
		errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith404) ||
		errors.Is(err, whatsmeow.ErrMediaDownloadFailedWith410)
}

// IsNoURL tells if a download failed because the message has no download path.
func IsNoURL(err error) bool { return errors.Is(err, whatsmeow.ErrNoURLPresent) }

// IsPictureHidden tells if a profile picture is not set or not visible to us.
func IsPictureHidden(err error) bool {
	return errors.Is(err, whatsmeow.ErrProfilePictureNotSet) || errors.Is(err, whatsmeow.ErrProfilePictureUnauthorized)
}

// MediaRetryOutcome is the answer of the phone to a media retry request.
type MediaRetryOutcome struct {
	// Success is true if the phone uploaded the file again. DirectPath is the new path.
	Success    bool
	DirectPath string
	// NotFound is true if the phone does not have the file any more.
	NotFound bool
	// Detail describes any other result.
	Detail string
}

// DecryptMediaRetry reads the answer to a media retry request. The error is
// set if the answer cannot be decrypted with the media key.
func DecryptMediaRetry(evt *events.MediaRetry, mediaKey []byte) (MediaRetryOutcome, error) {
	notif, err := whatsmeow.DecryptMediaRetryNotification(evt, mediaKey)
	if errors.Is(err, whatsmeow.ErrMediaNotAvailableOnPhone) {
		return MediaRetryOutcome{NotFound: true, Detail: err.Error()}, nil
	}
	if err != nil {
		return MediaRetryOutcome{}, err
	}
	switch notif.GetResult() {
	case waMmsRetry.MediaRetryNotification_SUCCESS:
		if notif.GetDirectPath() == "" {
			return MediaRetryOutcome{Detail: "the phone sent no new path"}, nil
		}
		return MediaRetryOutcome{Success: true, DirectPath: notif.GetDirectPath()}, nil
	case waMmsRetry.MediaRetryNotification_NOT_FOUND:
		return MediaRetryOutcome{NotFound: true, Detail: "the phone does not have the file"}, nil
	default:
		return MediaRetryOutcome{Detail: "media retry result " + notif.GetResult().String()}, nil
	}
}
