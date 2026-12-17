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
// it does not read armor as one. Text outside the blocks is left out, as gpg leaves it out of an import.
func keyring(file []byte) ([]byte, error) {
	blocks, _, err := readArmor(file)
	if err != nil {
		return nil, err
	}
	var packets []byte
	for _, block := range blocks {
		if block.kind != publicKeyBlock {
			return nil, errNotPublicKey
		}
		packets = append(packets, block.data...)
	}
	if len(packets) == 0 {
		return nil, errNoPublicKey
	}
	return packets, nil
}

// The packet that a detached signature is, and what it may sign: a document of bytes or of text.
const (
	packetSignature  = 2
	signatureOfBytes = 0x00
	signatureOfText  = 0x01
)

// detachedSignature returns nil when the block is the armor of one signature packet of a document, and nothing else. gpg is
// given no other block as a signature: a signed message would have it verify what the message holds and not the commit, a
// standalone signature signs no document at all, and a second packet is a second signer whose verdict has to be told apart.
func detachedSignature(block []byte) error {
	blocks, outside, err := readArmor(block)
	if err != nil || outside || len(blocks) != 1 || blocks[0].kind != signatureBlock {
		return errSignature
	}
	tag, body, rest, ok := nextPacket(blocks[0].data)
	// The body starts with the version of the signature and then its type.
	if !ok || tag != packetSignature || len(rest) != 0 || len(body) < 2 || body[0] < 4 || body[0] > 6 ||
		(body[1] != signatureOfBytes && body[1] != signatureOfText) {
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
