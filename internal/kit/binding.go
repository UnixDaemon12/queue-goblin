package kit

import "bytes"

// What binds a statement or an answer to the message that carries it
// (6.1, 6.3, defect fixes 12.4.3 and 12.4.4). Each refusal is a mismatch:
// authentic, but bound elsewhere.

// CheckBinding is the consumer's check 4 of 6.3 on the fields the kit
// sees (12.4.4): the response's pair ID and both epochs equal the
// request's, because fields 5 to 7 echo the request it answers. The one
// exception is the status answer allowed (3.9), which the caller names:
// it answers a pending request (no pair ID, both epochs 0) with a 16-byte
// pair ID and both epochs 1, and nothing else may. Its refusal matches
// ErrUnbound (and ErrMismatch): the consumer refuses the response. The
// generation's check (6.7) needs the record's high-water mark and stays
// the caller's. A new epoch reaches the consumer only through an attached
// statement (AttachedRotation) or the rotated answer to its own rotate.
func CheckBinding(req *Request, o *Opened, allowed bool) error {
	if allowed {
		if len(req.Pair) != 0 || req.EpochC != 0 || req.EpochP != 0 {
			return unbound("only a pending request's status answer can be allowed")
		}
		if len(o.Pair) != 16 || o.EpochC != 1 || o.EpochP != 1 {
			return unbound("allowed carries a pair ID and both epochs at 1")
		}
		return nil
	}
	if !bytes.Equal(o.Pair, req.Pair) || o.EpochC != req.EpochC || o.EpochP != req.EpochP {
		return unbound("the response's pair ID or epochs are not the request's")
	}
	return nil
}

// AttachedRotation is the provider's rotation statement a consumer
// applies from a response (6.3 field 14, 6.5), and only after check 4: it
// runs CheckBinding first (not for allowed, which carries no statement),
// then verifies both signatures against provider, the key the request
// addressed, then requires that the statement names the response's pair
// ID and the role provider (6.1, 12.4.3), the request's epoch_p plus 1
// (6.5), and as audience the request's consumer key or one of previous,
// the consumer's earlier keys for that record that it still accepts
// (6.5). On success the next request addresses rot.New at rot.Epoch.
//
// ok is false, with no error, when the response attaches nothing, or
// attaches the statement the request already followed: the provider
// attaches its statement to every answer until the consumer moves, so an
// answer to a request that addressed the statement's new key at its
// epoch (one refused at check 5, 6 or 7, say) may still carry it. That
// is read from the statement's own frame, unverified, since nothing is
// applied.
//
// An error that matches ErrUnbound is check 4's: the consumer refuses the
// response itself. Any other error is the statement's alone: the
// consumer ignores and records it, and the response stands (section 10,
// case 6).
func AttachedRotation(req *Request, o *Opened, provider PublicKey, previous ...KeyID) (rot Rotation, ok bool, err error) {
	if err := CheckBinding(req, o, false); err != nil {
		return Rotation{}, false, err
	}
	if len(o.Attached) == 0 || followed(req, o) {
		return Rotation{}, false, nil
	}
	r, err := VerifyRotation(o.Attached, provider)
	if err != nil {
		return Rotation{}, false, err
	}
	audOK := r.Audience.Equal(req.Consumer)
	for _, p := range previous {
		audOK = audOK || r.Audience.Equal(p)
	}
	switch {
	case !bytes.Equal(r.Pair[:], o.Pair):
		return Rotation{}, false, mismatch("the attached rotation names another pair")
	case r.Role != RoleProvider:
		return Rotation{}, false, mismatch("an attached rotation is the provider's")
	case r.Epoch != req.EpochP+1:
		return Rotation{}, false, mismatch("the attached rotation's epoch is not the request's epoch_p plus 1")
	case !audOK:
		return Rotation{}, false, mismatch("the attached rotation names another audience")
	}
	return r, true, nil
}

// followed reports an attached statement the request already followed:
// the provider's, for the response's pair, whose new key the request
// addressed at its epoch.
func followed(req *Request, o *Opened) bool {
	st, _, _, err := ParseAttached(o.Attached)
	if err != nil {
		return false
	}
	r, err := ParseRotation(st)
	return err == nil && r.Role == RoleProvider && bytes.Equal(r.Pair[:], o.Pair) &&
		r.Epoch == req.EpochP && r.New.ID().Equal(req.Audience)
}

// RevokeFor reads the revoke statement a signed request carries (6.6):
// its pair ID and its audience are the request's (6.1, 12.4.3).
func RevokeFor(req *Request, body []byte) (Revoke, error) {
	r, err := ParseRevoke(body)
	if err != nil {
		return Revoke{}, err
	}
	if !bytes.Equal(r.Pair[:], req.Pair) || !r.Audience.Equal(req.Audience) {
		return Revoke{}, mismatch("the revoke names another pair or audience than its request")
	}
	return r, nil
}

// BundleRequestFor reads the bundles statement a signed request carries
// (6.4): its pair ID is the request's (6.1, 12.4.3).
func BundleRequestFor(req *Request, body []byte) (BundleRequest, error) {
	r, err := ParseBundleRequest(body)
	if err != nil {
		return BundleRequest{}, err
	}
	if !bytes.Equal(r.Pair[:], req.Pair) {
		return BundleRequest{}, mismatch("the bundles statement names another pair than its request")
	}
	return r, nil
}

// ReverseDeliveryFor reads the reverse delivery a signed request carries
// (3.10): its forward pair ID is the request's (6.1, 12.4.3).
func ReverseDeliveryFor(req *Request, body []byte) (ReverseDelivery, error) {
	r, err := ParseReverseDelivery(body)
	if err != nil {
		return ReverseDelivery{}, err
	}
	if !bytes.Equal(r.Forward[:], req.Pair) {
		return ReverseDelivery{}, mismatch("the reverse delivery names another forward pair than its request")
	}
	return r, nil
}

// RotationFor verifies the consumer's rotation a signed rotate request
// carries (6.5) against old, the key that signed the request, and checks
// that its pair ID is the request's (6.1, 12.4.3). Its role, epoch and
// audience (the receiver's current or previous key for that record,
// 6.5) are the provider's checks.
func RotationFor(req *Request, body []byte, old PublicKey) (Rotation, error) {
	r, err := VerifyRotation(body, old)
	if err != nil {
		return Rotation{}, err
	}
	if !bytes.Equal(r.Pair[:], req.Pair) {
		return Rotation{}, mismatch("the rotation names another pair than its request")
	}
	return r, nil
}
