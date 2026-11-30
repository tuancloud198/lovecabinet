package users

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha1"
	"crypto/sha256"
	"crypto/subtle"
	_ "embed"
	"encoding/base64"
	"errors"
	"fmt"
	"hash"
	"strconv"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/scrypt"
)

// Passwords are stored like Django's (settings.PASSWORD_HASHERS): new hashes are
// pbkdf2_sha256$600000$<salt>$<base64 hash> (common/hashers.py: OWASP's count instead of Django's 1,000,000);
// pbkdf2_sha1 and scrypt hashes still verify and are re-hashed on the next login, like Django's check_password
// setter.
const (
	Iterations        = 600_000
	randomChars       = "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789" // django.utils.crypto.RANDOM_STRING_CHARS
	saltLength        = 22                                                               // ceil(128 bits / log2(62))
	unusablePrefix    = "!"
	unusableSuffixLen = 40
)

// errHasherUnavailable: Argon2 / bcrypt hashes are listed in PASSWORD_HASHERS but their libraries aren't
// installed, so Django fails with a server error on them; so do we.
var errHasherUnavailable = errors.New("password hasher library not available")

// randomString is django.utils.crypto.get_random_string.
func randomString(n int) string {
	b := make([]byte, n)
	for i := range b {
		b[i] = randomChars[randIndex(len(randomChars))]
	}
	return string(b)
}

func randIndex(n int) int {
	// rejection sampling: uniform like secrets.choice
	limit := 256 - 256%n
	var one [1]byte
	for {
		if _, err := rand.Read(one[:]); err != nil {
			panic(err)
		}
		if int(one[0]) < limit {
			return int(one[0]) % n
		}
	}
}

func pbkdf2Encode(algorithm string, h func() hash.Hash, size int, password, salt string, iterations int) string {
	key, err := pbkdf2.Key(h, password, []byte(salt), iterations, size)
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("%s$%d$%s$%s", algorithm, iterations, salt, base64.StdEncoding.EncodeToString(key))
}

// MakePassword is Django's make_password(password) with the default hasher.
func MakePassword(password string) string {
	return pbkdf2Encode("pbkdf2_sha256", sha256.New, sha256.Size, password, randomString(saltLength), Iterations)
}

// UnusablePassword is make_password(None) (set_unusable_password): never matches.
func UnusablePassword() string { return unusablePrefix + randomString(unusableSuffixLen) }

// CheckPassword is Django's verify_password: (correct, must re-hash). Like Django, a missing/unusable hash
// still costs one default-hasher run so the timing doesn't tell which accounts exist.
func CheckPassword(password, encoded string) (bool, bool, error) {
	if strings.HasPrefix(encoded, unusablePrefix) {
		MakePassword(randomString(unusableSuffixLen))
		return false, false, nil
	}
	algorithm, _, _ := strings.Cut(encoded, "$")
	switch algorithm {
	case "pbkdf2_sha256", "pbkdf2_sha1":
		parts := strings.SplitN(encoded, "$", 4)
		if len(parts) != 4 {
			return false, false, errors.New("malformed pbkdf2 hash")
		}
		iterations, err := strconv.Atoi(parts[1])
		if err != nil || iterations <= 0 {
			return false, false, errors.New("malformed pbkdf2 hash")
		}
		var again string
		if algorithm == "pbkdf2_sha256" {
			again = pbkdf2Encode(algorithm, sha256.New, sha256.Size, password, parts[2], iterations)
		} else {
			again = pbkdf2Encode(algorithm, sha1.New, sha1.Size, password, parts[2], iterations)
		}
		correct := subtle.ConstantTimeCompare([]byte(encoded), []byte(again)) == 1
		changed := algorithm != "pbkdf2_sha256"
		mustUpdate := changed || iterations != Iterations || saltTooShort(parts[2])
		if !correct && !changed && mustUpdate && Iterations > iterations {
			// harden_runtime: close the timing gap with the default work factor
			pbkdf2Encode(algorithm, sha256.New, sha256.Size, password, parts[2], Iterations-iterations)
		}
		return correct, mustUpdate, nil
	case "scrypt":
		parts := strings.SplitN(encoded, "$", 6)
		if len(parts) != 6 {
			return false, false, errors.New("malformed scrypt hash")
		}
		n, err1 := strconv.Atoi(parts[1])
		r, err2 := strconv.Atoi(parts[3])
		p, err3 := strconv.Atoi(parts[4])
		if err1 != nil || err2 != nil || err3 != nil {
			return false, false, errors.New("malformed scrypt hash")
		}
		key, err := scrypt.Key([]byte(password), []byte(parts[2]), n, r, p, 64)
		if err != nil {
			return false, false, err
		}
		again := fmt.Sprintf("scrypt$%d$%s$%d$%d$%s", n, parts[2], r, p, base64.StdEncoding.EncodeToString(key))
		return subtle.ConstantTimeCompare([]byte(encoded), []byte(again)) == 1, true, nil
	case "argon2", "bcrypt_sha256":
		return false, false, errHasherUnavailable
	}
	// gibberish or a hasher that isn't configured
	MakePassword(randomString(unusableSuffixLen))
	return false, false, nil
}

// saltTooShort is must_update_salt: fewer than 128 bits of entropy (older Django's 12-character salts).
func saltTooShort(salt string) bool {
	return float64(len(salt))*5.954196310386876 < 128 // log2(62)
}

// ---- AUTH_PASSWORD_VALIDATORS: MinimumLengthValidator(8), CommonPasswordValidator, NumericPasswordValidator.

//go:embed common-passwords.txt.gz
var commonPasswordsGz []byte

var (
	commonOnce      sync.Once
	commonPasswords map[string]struct{}
)

func loadCommonPasswords() {
	commonPasswords = make(map[string]struct{}, 20000)
	zr, err := gzip.NewReader(bytes.NewReader(commonPasswordsGz))
	if err != nil {
		panic(err)
	}
	sc := bufio.NewScanner(zr)
	for sc.Scan() {
		commonPasswords[pyStrip(sc.Text())] = struct{}{}
	}
}

// IsCommonPassword is CommonPasswordValidator: password.lower().strip() in Django's list of 20,000.
func IsCommonPassword(password string) bool {
	commonOnce.Do(loadCommonPasswords)
	_, found := commonPasswords[pyStrip(strings.ToLower(password))]
	return found
}

// ValidatePassword is validate_password(): every failing validator's message, in settings order.
func ValidatePassword(password string) []string {
	var msgs []string
	if utf8.RuneCountInString(password) < 8 {
		msgs = append(msgs, "This password is too short. It must contain at least 8 characters.")
	}
	if IsCommonPassword(password) {
		msgs = append(msgs, "This password is too common.")
	}
	if isDigits(password) {
		msgs = append(msgs, "This password is entirely numeric.")
	}
	return msgs
}

// isDigits is Python's str.isdigit(): non-empty and every character a digit (decimal digits plus the other
// digit characters such as superscripts).
func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !unicode.IsDigit(r) && !isOtherDigit(r) {
			return false
		}
	}
	return true
}

// isOtherDigit: Unicode Numeric_Type=Digit characters outside Nd (superscripts, circled/parenthesized digits).
func isOtherDigit(r rune) bool {
	switch {
	case r == 0xB2 || r == 0xB3 || r == 0xB9, r == 0x2070, r >= 0x2074 && r <= 0x2079, r >= 0x2080 && r <= 0x2089,
		r >= 0x2460 && r <= 0x2468, r >= 0x2474 && r <= 0x247C, r >= 0x2488 && r <= 0x2490, r == 0x24EA,
		r >= 0x24F5 && r <= 0x24FD, r == 0x24FF, r >= 0x2776 && r <= 0x277E, r >= 0x2780 && r <= 0x2788,
		r >= 0x278A && r <= 0x2792, r >= 0x1369 && r <= 0x1371, r == 0x19DA, r >= 0x10A40 && r <= 0x10A43,
		r >= 0x10E60 && r <= 0x10E68, r >= 0x11052 && r <= 0x1105A, r >= 0x1F100 && r <= 0x1F10A:
		return true
	}
	return false
}

// pyStrip is Python's str.strip(): Unicode whitespace plus the ASCII separators \x1c-\x1f.
func pyStrip(s string) string {
	return strings.TrimFunc(s, isPySpace)
}

func isPySpace(r rune) bool {
	return unicode.IsSpace(r) || (r >= 0x1c && r <= 0x1f)
}
