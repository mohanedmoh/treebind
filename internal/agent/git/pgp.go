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
	"errors"
	"fmt"
	"strings"
)

// This file reads as much of OpenPGP as the agent decides for itself before gpg sees anything (docs/adr/0077): the armor of
// RFC 9580, section 6, and the header of a packet, section 4.2. The keys and the signatures are gpg's to check.

// The kinds of armor that are read.
const (
	publicKeyBlock = "PUBLIC KEY BLOCK"
	signatureBlock = "SIGNATURE"
)

var (
	errArmor        = errors.New("it holds a block that cannot be read")
	errNoPublicKey  = errors.New("it holds no public key block")
	errNotPublicKey = errors.New("it holds a block that is not a public key")
	errSignature    = errors.New("it is not one detached signature")
	errPacket       = errors.New("it holds a packet that cannot be read")
	errFirstPacket  = errors.New("it holds a block that does not begin with a public key, as the certificate that revokes a key does: " +
		"import the certificate into the key and export the key again")
	errKeyTwice = errors.New("it holds the same key more than once, and gpg reads the first copy only: " +
		"export the key once, with its revocations and its expiry")
)

// armoredBlock is one block of armor: its kind and the packets that it holds.
type armoredBlock struct {
	kind string
	data []byte
}

// readArmor reads every block of armor in the text, and says whether there is anything but blank lines outside the blocks.
// A line is read without its trailing spaces, so that the line ends of another system do not matter.
func readArmor(text []byte) (blocks []armoredBlock, outside bool, err error) {
	const (
		between = iota
		headers
		body
	)
	state, kind, encoded, checksum := between, "", "", ""
	for line := range strings.Lines(string(text)) {
		line = strings.TrimRight(line, "\r\n\t ")
		switch state {
		case between:
			if rest, found := strings.CutPrefix(line, "-----BEGIN PGP "); found && strings.HasSuffix(rest, "-----") {
				state, kind, encoded, checksum = headers, strings.TrimSuffix(rest, "-----"), "", ""
			} else if line != "" {
				outside = true
			}
		case headers:
			// Each header is a name, a colon and a value, and an empty line ends them.
			switch {
			case line == "":
				state = body
			case strings.HasPrefix(line, "-----") || !strings.Contains(line, ":"):
				return nil, outside, errArmor
			}
		case body:
			switch {
			case line == "-----END PGP "+kind+"-----":
				data, err := decodeArmor(encoded, checksum)
				if err != nil {
					return nil, outside, err
				}
				blocks = append(blocks, armoredBlock{kind: kind, data: data})
				state = between
			case strings.HasPrefix(line, "-----") || checksum != "":
				// Only the end line follows the checksum.
				return nil, outside, errArmor
			case strings.HasPrefix(line, "="):
				checksum = line[1:]
				if checksum == "" {
					return nil, outside, errArmor
				}
			default:
				encoded += line
			}
		}
	}
	if state != between {
		return nil, outside, errArmor
	}
	return blocks, outside, nil
}

// decodeArmor decodes the base64 of a block, and checks its CRC-24 when the block has one.
func decodeArmor(encoded, checksum string) ([]byte, error) {
	data, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil || len(data) == 0 {
		return nil, errArmor
	}
	if checksum == "" {
		return data, nil
	}
	sum, err := base64.StdEncoding.DecodeString(checksum)
	crc := crc24(data)
	if err != nil || !bytes.Equal(sum, []byte{byte(crc >> 16), byte(crc >> 8), byte(crc)}) {
		return nil, errArmor
	}
	return data, nil
}

// crc24 is the checksum of armor (RFC 9580, section 6.1.1).
func crc24(data []byte) uint32 {
	crc := uint32(0xB704CE)
	for _, b := range data {
		crc ^= uint32(b) << 16
		for range 8 {
			crc <<= 1
			if crc&0x1000000 != 0 {
				crc ^= 0x1864CFB
			}
		}
	}
	return crc & 0xFFFFFF
}

// keyring is the packets of every public key block in the file, one block after the other, which is a key ring that gpg reads:
// it does not read armor as one. Text outside the blocks is left out, as gpg leaves it out of an import. The packets are the
// parts of a public key and nothing else (checkKeyPackets), because gpg reads a ring as it is: it does not merge two copies of a
// key as an import does, and it stops at a packet that it cannot read.
func keyring(file []byte) ([]byte, error) {
	blocks, _, err := readArmor(file)
	if err != nil {
		return nil, err
	}
	var packets []byte
	listed := map[string]bool{}
	for _, block := range blocks {
		if block.kind != publicKeyBlock {
			return nil, errNotPublicKey
		}
		if err := checkKeyPackets(block.data, listed); err != nil {
			return nil, err
		}
		packets = append(packets, block.data...)
	}
	if len(packets) == 0 {
		return nil, errNoPublicKey
	}
	return packets, nil
}

// The packets that a public key is made of (RFC 9580, section 10.1): the key, its user IDs and attributes, its subkeys, and the
// signatures of all of them, among which are its revocations. A key that gpg 2.4 can read has the version 4.
const (
	packetPublicKey     = 6
	packetUserID        = 13
	packetPublicSubkey  = 14
	packetUserAttribute = 17
	keyVersion          = 4
)

// checkKeyPackets reads the packets of a block of public keys, which has to hold what gpg reads as keys and nothing that it
// reads as something else. Each of these would make a key in the file act otherwise than its owner means:
//
//   - A block that begins with anything but a key, such as the certificate that revokes a key, which gpg takes into the key
//     that it imports it into and ignores in a ring that holds no such key before it.
//   - A key that is there twice. gpg takes the first copy, so a copy with a revocation or a new expiry after it counts for
//     nothing. Two copies of a key have the same key packet, whatever else was exported with it, so that packet is what tells
//     them apart; listed holds the ones that were seen, over every block of the file.
//   - A key of a version that gpg cannot read, or a packet that is not one of a public key, or does not parse. gpg ends the ring
//     at it, and the keys after it, or before it, are not found: the refusal of a commit would say that a key that is in the
//     file is not listed.
func checkKeyPackets(data []byte, listed map[string]bool) error {
	for first := true; len(data) > 0; first = false {
		tag, body, rest, ok := nextPacket(data)
		if !ok {
			return errPacket
		}
		switch tag {
		case packetPublicKey, packetPublicSubkey, packetUserID, packetUserAttribute, packetSignature:
		default:
			return fmt.Errorf("it holds a packet of a kind that a public key has no part in (tag %d)", tag)
		}
		if first && tag != packetPublicKey {
			return errFirstPacket
		}
		if tag == packetPublicKey || tag == packetPublicSubkey {
			if len(body) == 0 || body[0] != keyVersion {
				version := 0
				if len(body) > 0 {
					version = int(body[0])
				}
				return fmt.Errorf("it holds a key of version %d, and only keys of version %d are used", version, keyVersion)
			}
		}
		if tag == packetPublicKey {
			if listed[string(body)] {
				return errKeyTwice
			}
			listed[string(body)] = true
		}
		data = rest
	}
	return nil
}

// The packet that a detached signature is, and what it signs: a document of bytes, as git and a Git host sign a commit. A
// signature of a text is not taken: gpg turns the line ends of the document into one form before it checks, so that a commit
// with other line ends in it would verify with the signature of this one, under an id of its own.
const (
	packetSignature  = 2
	signatureOfBytes = 0x00
)

// detachedSignature returns nil when the block is the armor of one signature packet of a document, and nothing else. gpg is
// given no other block as a signature. A signed message and a standalone signature are refused by the gpg of the image, but the
// agent does not depend on how a version of gpg answers them, and a second packet is a second signer whose verdict has to be
// told apart.
func detachedSignature(block []byte) error {
	blocks, outside, err := readArmor(block)
	if err != nil || outside || len(blocks) != 1 || blocks[0].kind != signatureBlock {
		return errSignature
	}
	tag, body, rest, ok := nextPacket(blocks[0].data)
	// The body starts with the version of the signature and then its type.
	if !ok || tag != packetSignature || len(rest) != 0 || len(body) < 2 || body[0] < 4 || body[0] > 6 || body[1] != signatureOfBytes {
		return errSignature
	}
	return nil
}

// nextPacket splits the first packet off the data: its tag, its body and what follows it. A packet whose length is partial or
// is not said is not one that a signature has, and is not ok.
func nextPacket(data []byte) (tag byte, body, rest []byte, ok bool) {
	if len(data) < 2 || data[0]&0x80 == 0 {
		return 0, nil, nil, false
	}
	var length, start int
	if data[0]&0x40 != 0 {
		tag = data[0] & 0x3F
		switch first := int(data[1]); {
		case first < 192:
			length, start = first, 2
		case first < 224 && len(data) >= 3:
			length, start = (first-192)<<8+int(data[2])+192, 3
		case first == 255 && len(data) >= 6:
			length, start = int(binary.BigEndian.Uint32(data[2:6])), 6
		default:
			return 0, nil, nil, false
		}
	} else {
		tag = data[0] >> 2 & 0x0F
		switch kind := data[0] & 0x03; {
		case kind == 0:
			length, start = int(data[1]), 2
		case kind == 1 && len(data) >= 3:
			length, start = int(binary.BigEndian.Uint16(data[1:3])), 3
		case kind == 2 && len(data) >= 5:
			length, start = int(binary.BigEndian.Uint32(data[1:5])), 5
		default:
			return 0, nil, nil, false
		}
	}
	if length < 0 || length > len(data)-start {
		return 0, nil, nil, false
	}
	return tag, data[start : start+length], data[start+length:], true
}
