package winrm

import (
	"errors"
	"regexp"
	"strconv"
	"strings"

	"github.com/Hello-CTF/NexTerm/internal/msg"
	"github.com/jcmturner/gokrb5/v8/iana/errorcode"
	"github.com/jcmturner/gokrb5/v8/krberror"
	"github.com/jcmturner/gokrb5/v8/messages"
)

type kerberosFailure int

const (
	kerberosFailureUnknown kerberosFailure = iota
	kerberosFailureKDCUnreachable
	kerberosFailureKDCNotFound
	kerberosFailureClockSkew
	kerberosFailurePrincipalUnknown
	kerberosFailureSPNUnknown
	kerberosFailureBadPassword
	kerberosFailureAccountRevoked
	kerberosFailurePasswordExpired
	kerberosFailureEncryptionType
	kerberosFailureWrongRealm
	kerberosFailureTicketNotAccepted
	kerberosFailureRejected
	kerberosFailureNoMutualAuth
	kerberosFailureMutualAuth
)

var kerberosFailureMessages = map[kerberosFailure]string{
	kerberosFailureKDCUnreachable:    msg.T("Cannot reach the Kerberos KDC (domain controller): check the network, firewall (TCP 88), and KDC address"),
	kerberosFailureKDCNotFound:       msg.T("No Kerberos KDC found for the realm: DNS has no _kerberos._tcp SRV record; check the DNS settings or enter the KDC address in the Kerberos settings"),
	kerberosFailureClockSkew:         msg.T("Kerberos clock skew too large: this machine's time differs from the domain controller or target host by more than 5 minutes; synchronize the system time"),
	kerberosFailurePrincipalUnknown:  msg.T("Kerberos cannot find this user: check the user name and realm"),
	kerberosFailureSPNUnknown:        msg.T("The domain controller has no service principal name (SPN) for the target host: use the host's fully qualified domain name, or specify the SPN in the Kerberos settings"),
	kerberosFailureBadPassword:       msg.T("Kerberos pre-authentication failed: incorrect user name or password"),
	kerberosFailureAccountRevoked:    msg.T("Kerberos rejected the account: the account is disabled, locked, or expired"),
	kerberosFailurePasswordExpired:   msg.T("Kerberos rejected the account: the password has expired; change the password first"),
	kerberosFailureEncryptionType:    msg.T("The domain controller does not support the required encryption types: NexTerm Kerberos uses only AES; make sure AES is enabled for the account and the target host"),
	kerberosFailureWrongRealm:        msg.T("Incorrect Kerberos realm: enter the domain's DNS name, such as CORP.EXAMPLE.COM"),
	kerberosFailureTicketNotAccepted: msg.T("The target host cannot verify the Kerberos ticket: the SPN may be registered on another account, or the host's computer account password is out of sync with the domain"),
	kerberosFailureRejected:          msg.T("The target host rejected Kerberos authentication: make sure Kerberos authentication is enabled for WinRM and the user has remote management permission"),
	kerberosFailureNoMutualAuth:      msg.T("The target host returned no Kerberos mutual authentication reply; cannot set up WinRM message encryption"),
	kerberosFailureMutualAuth:        msg.T("The target host's Kerberos mutual authentication reply is invalid"),
}

// kerberosError is a classified Kerberos failure. Its text is the user-facing explanation; the library error stays
// available through Unwrap and carries no secrets.
type kerberosError struct {
	failure kerberosFailure
	cause   error
}

func newKerberosError(failure kerberosFailure, cause error) *kerberosError {
	return &kerberosError{failure: failure, cause: cause}
}

func (e *kerberosError) Error() string {
	if message, ok := kerberosFailureMessages[e.failure]; ok {
		return message
	}
	if e.cause == nil {
		return msg.T("Kerberos authentication failed")
	}
	return msg.Sprintf("Kerberos authentication failed: %s", e.cause.Error())
}

func (e *kerberosError) Unwrap() error {
	return e.cause
}

func kerberosFailureForCode(code int32) kerberosFailure {
	switch code {
	case errorcode.KRB_AP_ERR_SKEW:
		return kerberosFailureClockSkew
	case errorcode.KDC_ERR_C_PRINCIPAL_UNKNOWN:
		return kerberosFailurePrincipalUnknown
	case errorcode.KDC_ERR_S_PRINCIPAL_UNKNOWN:
		return kerberosFailureSPNUnknown
	case errorcode.KDC_ERR_PREAUTH_FAILED:
		return kerberosFailureBadPassword
	case errorcode.KDC_ERR_CLIENT_REVOKED:
		return kerberosFailureAccountRevoked
	case errorcode.KDC_ERR_KEY_EXPIRED:
		return kerberosFailurePasswordExpired
	case errorcode.KDC_ERR_ETYPE_NOSUPP:
		return kerberosFailureEncryptionType
	case errorcode.KDC_ERR_WRONG_REALM:
		return kerberosFailureWrongRealm
	case errorcode.KRB_AP_ERR_MODIFIED, errorcode.KRB_AP_ERR_BAD_INTEGRITY, errorcode.KRB_AP_ERR_NOKEY,
		errorcode.KRB_AP_ERR_BADKEYVER, errorcode.KRB_AP_ERR_NOT_US:
		return kerberosFailureTicketNotAccepted
	}
	return kerberosFailureUnknown
}

func classifyKerberosError(krbError messages.KRBError) error {
	return newKerberosError(kerberosFailureForCode(krbError.ErrorCode), krbError)
}

// gokrb5 flattens the KRB-ERROR it receives from the KDC into its error text ("KRB Error: (24) ..."), so the code
// is read back from there.
var krbErrorCodePattern = regexp.MustCompile(`KRB Error: \((\d+)\)`)

// classifyKerberosClientError explains an error from obtaining a ticket. kdcConfigured says whether the KDCs were
// given explicitly or come from DNS SRV discovery.
func classifyKerberosClientError(err error, kdcConfigured bool) error {
	if err == nil {
		return nil
	}
	var classified *kerberosError
	if errors.As(err, &classified) {
		return err
	}
	var krbError messages.KRBError
	if errors.As(err, &krbError) {
		return classifyKerberosError(krbError)
	}
	text := err.Error()
	if match := krbErrorCodePattern.FindStringSubmatch(text); match != nil {
		if code, convErr := strconv.ParseInt(match[1], 10, 32); convErr == nil {
			return newKerberosError(kerberosFailureForCode(int32(code)), err)
		}
	}
	var libraryError krberror.Krberror
	if errors.As(err, &libraryError) {
		switch libraryError.RootCause {
		case krberror.NetworkingError:
			if !kdcConfigured && kerberosSRVLookupFailed(text) {
				return newKerberosError(kerberosFailureKDCNotFound, err)
			}
			return newKerberosError(kerberosFailureKDCUnreachable, err)
		case krberror.KRBMsgError:
			// The KDC answered without asking for pre-authentication and the reply did not decrypt with the
			// password's key.
			if strings.Contains(text, "password/keytab incorrect") {
				return newKerberosError(kerberosFailureBadPassword, err)
			}
		}
	}
	return newKerberosError(kerberosFailureUnknown, err)
}

var kerberosSRVPattern = regexp.MustCompile(`(?i)SRV|_kerberos\._tcp|no such host`)

func kerberosSRVLookupFailed(text string) bool {
	return kerberosSRVPattern.MatchString(text)
}
