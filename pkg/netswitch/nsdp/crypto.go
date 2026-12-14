package nsdp

import (
	"errors"
	"fmt"
	"net"
	"slices"
)

var (
	// ErrInvalidEncryptionMode is returned for an unknown encryption mode.
	ErrInvalidEncryptionMode = errors.New("invalid encryption mode")
	// ErrInvalidPasswordLength is returned if the password is empty or too
	// long for the encryption mode.
	ErrInvalidPasswordLength = errors.New("invalid password length")
)

// simpleKey is the key of the simple encryption of passwords.
const simpleKey = "NtgrSmartSwitchRock"

// Lengths of the hashes and the parts of their input.
const (
	nonceLen       = 4
	hash32Len      = 4
	hash64Len      = 8
	hash32MaxChars = 16
	hash64MaxChars = hash64Len * 3
)

// EncryptPassword encrypts the password of a write request for the encryption
// mode of the switch with the MAC address. The hash modes also need the nonce
// the switch provided.
//
// Reference: https://github.com/rhulme/ProSafeLinux/blob/bdd8f55a67f2b5930377ed3a055bd29a9a6fc019/psl_class.py#L538
func EncryptPassword(mode EncryptionMode, mac net.HardwareAddr, nonce, password []byte) ([]byte, error) {
	switch mode {
	case EncryptionModeNone:
		return password, nil
	case EncryptionModeSimple:
		return xorKey(password, []byte(simpleKey)), nil
	case EncryptionModeHash32, EncryptionModeHash64:
		return hashPassword(mode, mac, nonce, password)
	default:
		return nil, fmt.Errorf("%w: 0x%02X", ErrInvalidEncryptionMode, uint8(mode))
	}
}

// xorKey returns data XOR key, as long as the shorter of both.
func xorKey(data, key []byte) []byte {
	out := make([]byte, min(len(data), len(key)))
	for i := range out {
		out[i] = data[i] ^ key[i]
	}

	return out
}

// hashPassword returns the hash of the password for the hash modes, seeded
// with the MAC address of the switch and its nonce.
func hashPassword(mode EncryptionMode, mac net.HardwareAddr, nonce, password []byte) ([]byte, error) {
	if len(password) == 0 || (mode == EncryptionModeHash64 && len(password) > hash64MaxChars) {
		return nil, fmt.Errorf("%w: %d characters for %s", ErrInvalidPasswordLength, len(password), mode)
	}

	hash := hashSeed(mac, nonce)

	if mode == EncryptionModeHash32 {
		return hash32(hash, password), nil
	}

	return hash64(hash, password), nil
}

// hashSeed returns the 4 bytes both hash modes start from.
func hashSeed(macAddr net.HardwareAddr, nonce []byte) []byte {
	mac := macBytes(macAddr)

	var seed [nonceLen]byte

	copy(seed[:], nonce)

	return []byte{
		mac[1] ^ mac[5] ^ seed[3] ^ seed[2],
		mac[0] ^ mac[4] ^ seed[3] ^ seed[1],
		mac[2] ^ mac[3] ^ seed[0] ^ seed[2],
		mac[4] ^ mac[5] ^ seed[0] ^ seed[1],
	}
}

// hash32 mixes up to 16 characters of the password into the seed.
func hash32(hash, password []byte) []byte {
	for index := range min(len(password), hash32MaxChars) {
		var slot int
		if index < 4 || index > 7 {
			slot = (index + 3) % hash32Len //nolint:mnd // Part of the algorithm.
			slot ^= slot / 2               //nolint:mnd // Part of the algorithm.
		} else {
			slot = 3 - index%hash32Len //nolint:mnd // Part of the algorithm.
		}

		hash[slot] ^= password[index]
	}

	return hash
}

// hash64 doubles the seed and mixes the password into it, which must have at
// least one and at most 24 characters.
func hash64(seed, password []byte) []byte {
	hash := slices.Concat(seed, seed)
	hash[6] ^= password[0]

	for index, char := range password {
		hash[index/3] ^= char

		if index < 6 && index%2 != 0 {
			hash[7] ^= char
		}
	}

	return hash
}
