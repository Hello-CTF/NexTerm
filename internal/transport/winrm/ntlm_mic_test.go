package winrm

import (
	"bytes"
	"encoding/binary"
	"testing"
)

const (
	ntlmTestNegotiateVersion = 0x02000000
	// Unicode, NTLM, sign, seal, extended session security, target info, 128 bit, 56 bit and key exchange.
	ntlmTestSealingFlags = 0xe0888231
)

func ntlmTestAVPair(id uint16, value ...byte) []byte {
	pair := binary.LittleEndian.AppendUint16(nil, id)
	pair = binary.LittleEndian.AppendUint16(pair, uint16(len(value)))
	return append(pair, value...)
}

func ntlmTestChallenge(flags uint32, pairs ...[]byte) []byte {
	info := append(bytes.Join(pairs, nil), ntlmTestAVPair(0)...)
	challenge := make([]byte, 56, 56+len(info))
	copy(challenge, "NTLMSSP\x00")
	challenge[8] = 2
	binary.LittleEndian.PutUint32(challenge[20:], flags)
	copy(challenge[24:], []byte{1, 2, 3, 4, 5, 6, 7, 8})
	binary.LittleEndian.PutUint16(challenge[40:], uint16(len(info)))
	binary.LittleEndian.PutUint16(challenge[42:], uint16(len(info)))
	binary.LittleEndian.PutUint32(challenge[44:], 56)
	return append(challenge, info...)
}

// A server that sends a timestamp gets a message integrity code over all three messages, at the place MS-NLMP 2.2.1.3
// gives it: after the Version field, which is zero unless the server negotiated it.
func TestNTLMMessageIntegrityCode(t *testing.T) {
	computerName := ntlmTestAVPair(2, 'D', 0, 'O', 0, 'M', 0)
	timestamp := ntlmTestAVPair(7, 0, 0x90, 0xd3, 0x36, 0xb7, 0x34, 0xc3, 1)
	for _, test := range []struct {
		name      string
		challenge []byte
		avFlags   byte
		version   []byte
	}{
		{"with a version", ntlmTestChallenge(ntlmTestSealingFlags|ntlmTestNegotiateVersion, computerName, timestamp), 2, []byte{6, 1, 0xb1, 0x1d, 0, 0, 0, 15}},
		{"with flags of the server", ntlmTestChallenge(ntlmTestSealingFlags|ntlmTestNegotiateVersion, ntlmTestAVPair(6, 1, 0, 0, 0), timestamp), 3, []byte{6, 1, 0xb1, 0x1d, 0, 0, 0, 15}},
		{"without a version", ntlmTestChallenge(ntlmTestSealingFlags, computerName, timestamp), 2, make([]byte, 8)},
	} {
		t.Run(test.name, func(t *testing.T) {
			var negotiate []byte
			token, sessionKey, _, err := negotiateAzureNTLMSessionKey("alice", "secret", func(message []byte) ([]byte, error) {
				negotiate = bytes.Clone(message)
				return test.challenge, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			serverKey, err := ntlmTestSessionKey(token)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(serverKey, sessionKey) {
				t.Fatal("client and server disagree on the session key")
			}
			if !bytes.Equal(token[64:72], test.version) {
				t.Fatalf("version = %x, want %x", token[64:72], test.version)
			}
			if !bytes.Contains(ntlmTestField(token, 20), ntlmTestAVPair(6, test.avFlags, 0, 0, 0)) {
				t.Fatal("the response does not announce the code, so a server could not tell that it was removed")
			}
			zeroed := bytes.Clone(token)
			clear(zeroed[72:88])
			if want := ntlmHmacMd5(serverKey, negotiate, test.challenge, zeroed); !bytes.Equal(token[72:88], want) {
				t.Fatalf("code = %x, want %x", token[72:88], want)
			}
		})
	}
}

func TestNTLMWithoutTimestampAnnouncesNoIntegrityCode(t *testing.T) {
	challenge := ntlmTestChallenge(ntlmTestSealingFlags|ntlmTestNegotiateVersion, ntlmTestAVPair(2, 'D', 0))
	token, sessionKey, _, err := negotiateAzureNTLMSessionKey("alice", "secret", func([]byte) ([]byte, error) { return challenge, nil })
	if err != nil {
		t.Fatal(err)
	}
	serverKey, err := ntlmTestSessionKey(token)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(serverKey, sessionKey) {
		t.Fatal("client and server disagree on the session key")
	}
	if bytes.Contains(ntlmTestField(token, 20), ntlmTestAVPair(6, 2, 0, 0, 0)) {
		t.Fatal("the response announces a code that is not there")
	}
}

func TestNTLMRefusesBrokenTargetInfo(t *testing.T) {
	challenge := ntlmTestChallenge(ntlmTestSealingFlags, ntlmTestAVPair(7, 1, 2, 3, 4, 5, 6, 7, 8))
	binary.LittleEndian.PutUint16(challenge[58:], 200)
	_, _, _, err := negotiateAzureNTLMSessionKey("alice", "secret", func([]byte) ([]byte, error) { return challenge, nil })
	if err == nil {
		t.Fatal("a pair that runs past the challenge was accepted")
	}
}
