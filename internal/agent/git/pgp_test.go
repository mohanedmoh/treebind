/*
Copyright The Treebind Authors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package git

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"strings"
	"testing"
)

// gpgArmored is a public key as gpg --armor writes it, with its CRC line: a throwaway Ed25519 key of nobody.
const gpgArmored = `-----BEGIN PGP PUBLIC KEY BLOCK-----

mDMEayQUfBYJKwYBBAHaRw8BAQdAK6baCaVLx4oRE/pi9do4IiHIvTJJRDTPmzMP
IHUCjvi0F1Rlc3QgPHRlc3RAZXhhbXBsZS5jb20+iJAEExYIADgWIQRUo/l6cs/T
w5ig7yhZuLxKkQRfwAUCayQUfAIbAwULCQgHAgYVCgkICwIEFgIDAQIeAQIXgAAK
CRBZuLxKkQRfwMcIAP4zxIfuywPVB18BiejjL7yXyi2fKy/E+3pfybe7yG/MQQD/
ajGxq12b+foJS33uIYzmk3xvrKJzue8nxbkSeSx06AQ=
=RETL
-----END PGP PUBLIC KEY BLOCK-----
`

// armor is a block of the kind with the data in it, as gpg --armor writes one, without the CRC line, which may be left out.
func armor(kind string, data []byte) string {
	encoded := base64.StdEncoding.EncodeToString(data)
	var block strings.Builder
	block.WriteString("-----BEGIN PGP " + kind + "-----\n\n")
	for len(encoded) > 64 {
		block.WriteString(encoded[:64] + "\n")
		encoded = encoded[64:]
	}
	block.WriteString(encoded + "\n-----END PGP " + kind + "-----\n")
	return block.String()
}

// The packet tags that the tests use.
const (
	tagSignature  = 2
	tagOnePass    = 4
	tagPublicKey  = 6
	tagCompressed = 8
	tagMarker     = 10
	tagLiteral    = 11
)

// newPacket is a packet with a header of the new format, with the shortest length that holds the body.
func newPacket(tag byte, body []byte) []byte {
	header := []byte{0xC0 | tag}
	switch n := len(body); {
	case n < 192:
		header = append(header, byte(n))
	case n < 8384:
		header = append(header, byte((n-192)>>8+192), byte(n-192))
	default:
		header = binary.BigEndian.AppendUint32(append(header, 255), uint32(n))
	}
	return append(header, body...)
}

// oldPacket is a packet with a header of the old format, whose length takes 1, 2 or 4 octets.
func oldPacket(tag byte, octets int, body []byte) []byte {
	switch octets {
	case 1:
		return append([]byte{0x80 | tag<<2, byte(len(body))}, body...)
	case 2:
		return append(binary.BigEndian.AppendUint16([]byte{0x80 | tag<<2 | 1}, uint16(len(body))), body...)
	}
	return append(binary.BigEndian.AppendUint32([]byte{0x80 | tag<<2 | 2}, uint32(len(body))), body...)
}

// signatureBody is the start of the body of a signature packet of the version and the type, and n more octets.
func signatureBody(version, kind byte, n int) []byte {
	return append([]byte{version, kind, 22, 8}, bytes.Repeat([]byte{7}, n)...)
}

func TestTheKeyringHoldsThePacketsOfEveryPublicKeyBlock(t *testing.T) {
	first := newPacket(tagPublicKey, bytes.Repeat([]byte{1}, 40))
	second := newPacket(tagPublicKey, bytes.Repeat([]byte{2}, 300))
	one := armor(publicKeyBlock, first)
	for name, test := range map[string]struct {
		file string
		want []byte
	}{
		"one block": {one, first},
		"two blocks and text around them": {
			"a note\n\n" + one + "and another\n" + armor(publicKeyBlock, second) + "the end\n", append(bytes.Clone(first), second...),
		},
		"CRLF line ends":                  {strings.ReplaceAll(one, "\n", "\r\n"), first},
		"armor headers":                   {strings.Replace(one, "-----\n\n", "-----\nVersion: a tool\nComment: a note\n\n", 1), first},
		"trailing spaces":                 {strings.ReplaceAll(one, "\n", "  \n"), first},
		"no line end after the last line": {strings.TrimSuffix(one, "\n"), first},
	} {
		got, err := keyring([]byte(test.file))
		if err != nil || !bytes.Equal(got, test.want) {
			t.Errorf("%s: keyring = %d octets, %v, want the %d octets of the packets", name, len(got), err, len(test.want))
		}
	}
}

func TestTheArmorThatGPGWritesIsReadAndItsChecksumIsChecked(t *testing.T) {
	got, err := keyring([]byte(gpgArmored))
	if err != nil || len(got) == 0 || got[0] != 0x98 {
		t.Fatalf("keyring = %x, %v, want the packets, the first an old-format public key packet", got, err)
	}
	for name, file := range map[string]string{
		"a changed checksum":  strings.Replace(gpgArmored, "=RETL", "=RETM", 1),
		"a changed character": strings.Replace(gpgArmored, "mDMEayQUfB", "mDMEayQUfC", 1),
	} {
		if _, err := keyring([]byte(file)); err == nil || err.Error() != "it holds a block that cannot be read" {
			t.Errorf("%s: err = %v, want a block that cannot be read", name, err)
		}
	}
}

func TestAFileThatIsNotPublicKeysIsRefused(t *testing.T) {
	const (
		none      = "it holds no public key block"
		notPublic = "it holds a block that is not a public key"
		unread    = "it holds a block that cannot be read"
	)
	public := armor(publicKeyBlock, newPacket(tagPublicKey, []byte("a key")))
	private := armor("PRIVATE KEY BLOCK", newPacket(5, []byte("a key")))
	for name, test := range map[string]struct{ file, want string }{
		"empty":                        {"", none},
		"only text":                    {"# nobody\n\nsigner@example.com ssh-ed25519 AAAA\n", none},
		"a private key":                {private, notPublic},
		"a public key and a private":   {public + private, notPublic},
		"a signature":                  {armor(signatureBlock, newPacket(tagSignature, signatureBody(4, 0, 4))), notPublic},
		"not base64":                   {strings.Replace(public, "-----\n\n", "-----\n\n!!!!\n", 1), unread},
		"no end line":                  {strings.Split(public, "-----END")[0], unread},
		"the end of another kind":      {strings.Replace(public, "END PGP PUBLIC KEY BLOCK", "END PGP SIGNATURE", 1), unread},
		"a block with nothing in it":   {"-----BEGIN PGP PUBLIC KEY BLOCK-----\n\n-----END PGP PUBLIC KEY BLOCK-----\n", unread},
		"no empty line before the key": {strings.Replace(public, "-----\n\n", "-----\n", 1), unread},
	} {
		got, err := keyring([]byte(test.file))
		if err == nil || err.Error() != test.want || got != nil {
			t.Errorf("%s: keyring = %d octets, %v, want %q", name, len(got), err, test.want)
		}
	}
}

func TestOnlyOneDetachedSignaturePacketIsASignature(t *testing.T) {
	good := newPacket(tagSignature, signatureBody(4, 0, 60))
	for name, packet := range map[string][]byte{
		"new format":                 good,
		"new format, two octets":     newPacket(tagSignature, signatureBody(4, 0, 400)),
		"new format, five octets":    newPacket(tagSignature, signatureBody(4, 0, 9000)),
		"old format, one octet":      oldPacket(tagSignature, 1, signatureBody(4, 0, 60)),
		"old format, two octets":     oldPacket(tagSignature, 2, signatureBody(4, 0, 460)),
		"old format, four octets":    oldPacket(tagSignature, 4, signatureBody(4, 0, 460)),
		"a signature over a text":    newPacket(tagSignature, signatureBody(4, 1, 60)),
		"version 5 of the signature": newPacket(tagSignature, signatureBody(5, 0, 60)),
		"version 6 of the signature": newPacket(tagSignature, signatureBody(6, 0, 60)),
	} {
		if err := detachedSignature([]byte(armor(signatureBlock, packet))); err != nil {
			t.Errorf("%s: %v, want a signature", name, err)
		}
	}

	block := armor(signatureBlock, good)
	two := append(bytes.Clone(good), good...)
	for name, text := range map[string]string{
		"two signature packets":             armor(signatureBlock, two),
		"two blocks":                        block + block,
		"text after the block":              block + "more\n",
		"text before the block":             "more\n" + block,
		"a literal data packet":             armor(signatureBlock, newPacket(tagLiteral, []byte("b\x00\x00\x00\x00\x00hello"))),
		"a one-pass signature packet first": armor(signatureBlock, append(newPacket(tagOnePass, signatureBody(3, 0, 9)), good...)),
		"a compressed packet":               armor(signatureBlock, newPacket(tagCompressed, []byte{1, 2, 3})),
		"a marker packet first":             armor(signatureBlock, append(newPacket(tagMarker, []byte("PGP")), good...)),
		"a standalone signature":            armor(signatureBlock, newPacket(tagSignature, signatureBody(4, 2, 60))),
		"a timestamp signature":             armor(signatureBlock, newPacket(tagSignature, signatureBody(4, 0x40, 60))),
		"version 3 of the signature":        armor(signatureBlock, newPacket(tagSignature, signatureBody(3, 0, 60))),
		"a partial length":                  armor(signatureBlock, append([]byte{0xC0 | tagSignature, 224}, signatureBody(4, 0, 0)...)),
		"an indeterminate length":           armor(signatureBlock, append([]byte{0x80 | tagSignature<<2 | 3}, signatureBody(4, 0, 9)...)),
		"a body cut short":                  armor(signatureBlock, good[:len(good)-1]),
		"a header cut short":                armor(signatureBlock, []byte{0xC0 | tagSignature, 255, 0}),
		"a body that is too short":          armor(signatureBlock, newPacket(tagSignature, []byte{4})),
		"not a packet":                      armor(signatureBlock, []byte("hello")),
		"a message block":                   armor("MESSAGE", good),
		"a public key block":                armor(publicKeyBlock, good),
		"no armor":                          string(good),
		"nothing":                           "",
	} {
		if err := detachedSignature([]byte(text)); err == nil {
			t.Errorf("%s: it was taken for a detached signature", name)
		}
	}
}
