package users

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"lovecabinet/api/internal/core"
)

func TestCheckPasswordDjangoHashes(t *testing.T) {
	cases := []struct {
		password, encoded string
		mustUpdate        bool
	}{
		// make_password('S3cret!pass') with common/hashers.py (600,000 iterations)
		{"S3cret!pass", "pbkdf2_sha256$600000$nKawD31yv1cN0IpTZGTqm8$Xw1FagZ2y9DOx4co8kx5o4cG7cQTsoz6HVe/Yrw/Qkc=", false},
		// Django's own 1,000,000-iteration hasher: correct, re-hashed on login
		{"Old!pass2026", "pbkdf2_sha256$1000000$xPXzbN3RPqfuDW7ZPzxTfY$zq+75flHDwAoB0NLu3hDHg750t2m5l+M8otHOFIHp/s=", true},
		// non-ASCII password, short (12-character) salt: must update for the salt
		{"mật khẩu ạ", "pbkdf2_sha256$600000$saltsaltsalt$1GImnLFukohiSALacK8tlg/y8i5FX075IQ9jFpoWQvk=", true},
		{"sha1pass!", "pbkdf2_sha1$1000$abcdefgh1234$qhuFNbd5ZZOb3Q7WCtxno2DPfek=", true},
		{"scrypt-pass1", "scrypt$16384$abcdefghijklmnopqrstuv$8$5$5LDLrRFnXvG3Y1YIjj1NpcjlsRV4Ti1HYHV/UqN+nvxqZQENYAt2Zw2L6GBEPpRClnxzyKW/DMVna68rFFKD9A==", true},
	}
	for _, tc := range cases {
		ok, update, err := CheckPassword(tc.password, tc.encoded)
		if err != nil || !ok || update != tc.mustUpdate {
			t.Errorf("%s: ok=%v update=%v err=%v", tc.encoded[:20], ok, update, err)
		}
		if ok, _, _ := CheckPassword(tc.password+"x", tc.encoded); ok {
			t.Errorf("%s: wrong password accepted", tc.encoded[:20])
		}
	}
}

func TestMakePasswordAndUnusable(t *testing.T) {
	encoded := MakePassword("LoadTest!2026x")
	if !regexp.MustCompile(`^pbkdf2_sha256\$600000\$[a-zA-Z0-9]{22}\$[A-Za-z0-9+/]{43}=$`).MatchString(encoded) {
		t.Fatalf("unexpected format %q", encoded)
	}
	ok, update, err := CheckPassword("LoadTest!2026x", encoded)
	if !ok || update || err != nil {
		t.Fatalf("own hash: ok=%v update=%v err=%v", ok, update, err)
	}
	unusable := UnusablePassword()
	if len(unusable) != 41 || unusable[0] != '!' {
		t.Fatalf("unusable %q", unusable)
	}
	if ok, _, _ := CheckPassword(unusable[1:], unusable); ok {
		t.Fatal("unusable password matched")
	}
	if _, _, err := CheckPassword("x", "argon2$argon2id$v=19$m=102400,t=2,p=8$c2FsdA$aGFzaA"); !errors.Is(err, errHasherUnavailable) {
		t.Fatal("argon2 should fail like Django without the library")
	}
	if ok, _, err := CheckPassword("x", "gibberish"); ok || err != nil {
		t.Fatal("gibberish hash")
	}
}

func TestValidatePassword(t *testing.T) {
	cases := map[string][]string{
		"123":                  {"This password is too short. It must contain at least 8 characters.", "This password is too common.", "This password is entirely numeric."},
		"Password":             {"This password is too common."},
		"12345678901":          {"This password is too common.", "This password is entirely numeric."},
		"secure-l0ng-password": nil,
		"98123764519823":       {"This password is entirely numeric."},
		"²³¹²³¹²³":             {"This password is entirely numeric."}, // str.isdigit() counts superscripts
		"zq9x":                 {"This password is too short. It must contain at least 8 characters."},
		"QWERTY":               {"This password is too short. It must contain at least 8 characters.", "This password is too common."},
	}
	for pw, want := range cases {
		if got := ValidatePassword(pw); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %q want %q", pw, got, want)
		}
	}
}

func TestTags(t *testing.T) {
	for _, in := range []string{"a7k2m9qx", "#a7k2m9qx", " #A7K2M9QX ", "##a7k2m9qx"} {
		if got := NormalizeTag(in); got != "#A7K2M9QX" {
			t.Errorf("NormalizeTag(%q) = %q", in, got)
		}
	}
	re := regexp.MustCompile(`^#[A-Z0-9]{8}$`)
	for i := 0; i < 500; i++ {
		tag := GenerateTag()
		if !re.MatchString(tag) || !strings.ContainsAny(tag, "0123456789") || !strings.ContainsAny(tag, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") {
			t.Fatalf("bad tag %q", tag)
		}
	}
	if k := generateKey(); !regexp.MustCompile(`^[0-9a-f]{40}$`).MatchString(k) {
		t.Fatalf("bad token key %q", k)
	}
}

func TestUsernameAndCharField(t *testing.T) {
	bad := "Enter a valid username. This value may contain only letters, numbers, and @/./+/-/_ characters."
	for name, want := range map[string]string{"minh_ạ": "", "a.b@c+d-e": "", "Ｍinh": "", "bad name!": bad, "á": bad} {
		if got := UsernameValid(name); got != want {
			t.Errorf("%q: %q", name, got)
		}
	}
	if NormalizeUsername("Ｍinh") != "Minh" {
		t.Error("NFKC")
	}
	f := core.NewForm(map[string]any{"username": "bad name!" + strings.Repeat("x", 150), "n": "a\x00b", "b": true, "blank": "  ", "num": json.Number("5"), "null": nil}, false)
	CharField(f, "username", true, false, 150, UsernameValid)
	CharField(f, "n", true, false, 0)
	CharField(f, "b", true, false, 0)
	CharField(f, "blank", true, false, 0)
	CharField(f, "missing", true, false, 0)
	CharField(f, "null", true, false, 0)
	if v, ok := CharField(f, "num", true, false, 0); v != "5" || !ok {
		t.Error("number as string")
	}
	want := core.Errors{
		"username": {bad, "Ensure this field has no more than 150 characters."},
		"n":        {"Null characters are not allowed."},
		"b":        {"Not a valid string."},
		"blank":    {"This field may not be blank."},
		"missing":  {"This field is required."},
		"null":     {"This field may not be null."},
	}
	if !reflect.DeepEqual(f.Errs, want) {
		t.Errorf("errors %v", f.Errs)
	}
}

func TestParseDate(t *testing.T) {
	for in, want := range map[string]string{"2000-01-02": "2000-01-02", "2000-1-2": "2000-01-02", "20000103": "2000-01-03"} {
		d, ok := parseDate(in)
		if !ok || d.Format("2006-01-02") != want {
			t.Errorf("%q -> %v %v", in, d, ok)
		}
	}
	for _, in := range []string{"", "2000-02-30", " 2000-01-02", "2000-13-01", "0000-01-01", "02/01/2000"} {
		if _, ok := parseDate(in); ok {
			t.Errorf("%q accepted", in)
		}
	}
}

// ---- Google ID tokens, signed with a local key

type fakeCerts map[string]*rsa.PublicKey

func (f fakeCerts) Keys(string) (map[string]*rsa.PublicKey, error) { return f, nil }

type downCerts struct{}

func (downCerts) Keys(string) (map[string]*rsa.PublicKey, error) {
	return nil, errTransport{errors.New("connect timeout")}
}

func signToken(t *testing.T, key *rsa.PrivateKey, header, claims map[string]any) string {
	enc := func(v any) string {
		b, _ := json.Marshal(v)
		return base64.RawURLEncoding.EncodeToString(b)
	}
	signed := enc(header) + "." + enc(claims)
	digest := sha256.Sum256([]byte(signed))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, 5 /* crypto.SHA256 */, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return signed + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestVerifyIDToken(t *testing.T) {
	key, _ := rsa.GenerateKey(rand.Reader, 2048)
	other, _ := rsa.GenerateKey(rand.Reader, 2048)
	certs := fakeCerts{"k1": &key.PublicKey, "k2": &other.PublicKey}
	now := time.Unix(1_800_000_000, 0)
	aud := "client.apps.googleusercontent.com"
	claims := func(over map[string]any) map[string]any {
		c := map[string]any{"iss": "https://accounts.google.com", "aud": aud, "sub": "1234567890", "email": "An.Nguyen@gmail.com",
			"email_verified": true, "name": "An Nguyễn", "iat": now.Unix() - 10, "exp": now.Unix() + 3600}
		for k, v := range over {
			if v == nil {
				delete(c, k)
			} else {
				c[k] = v
			}
		}
		return c
	}
	hdr := map[string]any{"alg": "RS256", "kid": "k1", "typ": "JWT"}

	got, err := VerifyIDToken(signToken(t, key, hdr, claims(nil)), aud, certs, now)
	if err != nil || got["sub"] != "1234567890" || !truthy(got["email_verified"]) {
		t.Fatalf("valid token: %v %v", got, err)
	}
	// no kid: every certificate is tried
	if _, err := VerifyIDToken(signToken(t, key, map[string]any{"alg": "RS256"}, claims(nil)), aud, certs, now); err != nil {
		t.Fatalf("no kid: %v", err)
	}
	// clock skew of 60 s on both ends
	if _, err := VerifyIDToken(signToken(t, key, hdr, claims(map[string]any{"iat": now.Unix() + 50, "exp": now.Unix() - 50})), aud, certs, now); err != nil {
		t.Fatalf("within skew: %v", err)
	}
	rejectedCases := map[string]string{
		"expired":        signToken(t, key, hdr, claims(map[string]any{"exp": now.Unix() - 61})),
		"too early":      signToken(t, key, hdr, claims(map[string]any{"iat": now.Unix() + 61})),
		"wrong audience": signToken(t, key, hdr, claims(map[string]any{"aud": "someone-else"})),
		"wrong key":      signToken(t, other, hdr, claims(nil)),
		"unknown kid":    signToken(t, key, map[string]any{"alg": "RS256", "kid": "nope"}, claims(nil)),
		"alg none":       signToken(t, key, map[string]any{"alg": "none", "kid": "k1"}, claims(nil)),
		"no exp":         signToken(t, key, hdr, claims(map[string]any{"exp": nil})),
		"segments":       "abc.def",
		"garbage":        "a.b.c",
	}
	for name, tok := range rejectedCases {
		_, err := VerifyIDToken(tok, aud, certs, now)
		var r errRejected
		if !errors.As(err, &r) {
			t.Errorf("%s: want rejection, got %v", name, err)
		}
	}
	tampered := signToken(t, key, hdr, claims(nil))
	parts := strings.Split(tampered, ".")
	parts[1] = base64.RawURLEncoding.EncodeToString([]byte(`{"iss":"https://accounts.google.com","aud":"` + aud + `","sub":"evil","iat":1,"exp":9999999999}`))
	if _, err := VerifyIDToken(strings.Join(parts, "."), aud, certs, now); err == nil {
		t.Error("tampered payload accepted")
	}
	// wrong issuer: GoogleAuthError in the library (not a ValueError): neither a rejection nor a transport error
	_, err = VerifyIDToken(signToken(t, key, hdr, claims(map[string]any{"iss": "evil.com"})), aud, certs, now)
	var r errRejected
	var tr errTransport
	if err == nil || errors.As(err, &r) || errors.As(err, &tr) {
		t.Errorf("wrong issuer: %v", err)
	}
	// certificates unreachable: a transport error, even for garbage
	if _, err := VerifyIDToken("garbage", aud, downCerts{}, now); !errors.As(err, &tr) {
		t.Errorf("down: %v", err)
	}
	if truthy(false) || truthy("") || truthy(nil) || !truthy("false") || truthy(json.Number("0")) {
		t.Error("truthy")
	}
}

func TestMaxAge(t *testing.T) {
	if maxAge("public, max-age=19873, must-revalidate, no-transform") != 19873*time.Second || maxAge("") != time.Hour {
		t.Error("maxAge")
	}
}

// ---- Avatars

func encodePNG(img image.Image) []byte {
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

func TestSquareJPEG(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 1200, 800))
	for y := 0; y < 800; y++ {
		for x := 0; x < 1200; x++ {
			c := color.NRGBA{0, 0, 255, 255}
			if x < 200 || x >= 1000 { // cropped away by the centered square
				c = color.NRGBA{255, 0, 0, 255}
			}
			src.SetNRGBA(x, y, c)
		}
	}
	out, err := SquareJPEG(encodePNG(src))
	if err != nil {
		t.Fatal(err)
	}
	img, format, err := image.Decode(bytes.NewReader(out))
	if err != nil || format != "jpeg" || img.Bounds().Dx() != 512 || img.Bounds().Dy() != 512 {
		t.Fatalf("got %v %s %v", img.Bounds(), format, err)
	}
	r, g, b, _ := img.At(5, 256).RGBA()
	if r>>8 > 40 || g>>8 > 40 || b>>8 < 200 {
		t.Errorf("edge pixel should be blue (center crop), got %d %d %d", r>>8, g>>8, b>>8)
	}
	for _, bad := range [][]byte{[]byte("not an image"), {}, []byte("\x00\x00\x00\x18ftypheic")} {
		_, err := SquareJPEG(bad)
		var apiErr *core.APIError
		if !errors.As(err, &apiErr) || apiErr.Status != 400 || apiErr.Body.([]string)[0] != msgBadImage {
			t.Errorf("bad image: %v", err)
		}
	}
	_, err = SquareJPEG(make([]byte, 30*1024*1024+1))
	var apiErr *core.APIError
	if !errors.As(err, &apiErr) || apiErr.Body.([]string)[0] != "Chọn ảnh tối đa 30 MB." {
		t.Errorf("too big: %v", err)
	}
}

// withOrientation inserts an EXIF APP1 segment (IFD0 with Orientation) after a JPEG's SOI marker.
func withOrientation(jpg []byte, orientation uint16) []byte {
	tiff := []byte("MM\x00\x2a\x00\x00\x00\x08")
	ifd := make([]byte, 2+12+4)
	binary.BigEndian.PutUint16(ifd[0:], 1)
	binary.BigEndian.PutUint16(ifd[2:], 0x0112)
	binary.BigEndian.PutUint16(ifd[4:], 3)
	binary.BigEndian.PutUint32(ifd[6:], 1)
	binary.BigEndian.PutUint16(ifd[10:], orientation)
	payload := append([]byte("Exif\x00\x00"), append(tiff, ifd...)...)
	seg := []byte{0xFF, 0xE1, 0, 0}
	binary.BigEndian.PutUint16(seg[2:], uint16(len(payload)+2))
	seg = append(seg, payload...)
	return append(append(append([]byte{}, jpg[:2]...), seg...), jpg[2:]...)
}

func TestExifOrientation(t *testing.T) {
	src := image.NewRGBA(image.Rect(0, 0, 40, 20))
	src.Set(0, 0, color.RGBA{255, 0, 0, 255}) // top-left marker
	var buf bytes.Buffer
	_ = jpeg.Encode(&buf, src, nil)
	tagged := withOrientation(buf.Bytes(), 6)
	if got := exifOrientation(tagged); got != 6 {
		t.Fatalf("orientation %d", got)
	}
	if exifOrientation(buf.Bytes()) != 1 || exifOrientation(encodePNG(src)) != 1 {
		t.Fatal("no EXIF should be 1")
	}
	if _, err := SquareJPEG(tagged); err != nil {
		t.Fatal(err)
	}
	// rotate 90° clockwise: 40×20 becomes 20×40 and the top-left pixel goes to the top-right
	rotated := orient(src, 6)
	if rotated.Bounds().Dx() != 20 || rotated.Bounds().Dy() != 40 || rotated.RGBAAt(19, 0).R != 255 {
		t.Fatalf("rotate: %v", rotated.Bounds())
	}
	if orient(src, 8).RGBAAt(0, 39).R != 255 || orient(src, 3).RGBAAt(39, 19).R != 255 || orient(src, 2).RGBAAt(39, 0).R != 255 {
		t.Fatal("other orientations")
	}
}

func TestToRGBDropsAlpha(t *testing.T) {
	src := image.NewNRGBA(image.Rect(0, 0, 1, 1))
	src.SetNRGBA(0, 0, color.NRGBA{10, 200, 30, 0}) // fully transparent, colour kept like Pillow's convert('RGB')
	got := toRGB(src).RGBAAt(0, 0)
	if got != (color.RGBA{10, 200, 30, 255}) {
		t.Fatalf("got %v", got)
	}
}
