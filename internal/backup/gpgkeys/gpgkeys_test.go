package gpgkeys

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"reflect"
	"strings"
	"testing"
	"time"
)

// sampleColons is `gpg --with-colons --fixed-list-mode --list-keys` output
// for one usable ed25519/cv25519 key and one revoked RSA key.
const sampleColons = `tru::1:1760000000:0:3:1:5
pub:u:255:22:AAAABBBBCCCCDDDD:1760000000:1860000000::u:::scESC:::::ed25519:::0:
fpr:::::::::0123456789ABCDEF0123456789ABCDEFAAAABBBB:
uid:u::::1760000000::HASH::Backup Ops \x3cops@example.com\x3e::::::::::0:
uid:r::::1760000000::HASH::Old <old@example.com>::::::::::0:
sub:u:255:18:EEEEFFFF00001111:1760000000::::::e:::::cv25519::
fpr:::::::::FFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFFF:
pub:r:4096:1:1111222233334444:1500000000:::-:::sc:::::::::0:
fpr:::::::::9999999999999999999999999999999911112222:
uid:r::::1500000000::HASH::Gone <gone@example.com>::::::::::0:
`

func TestParseColons(t *testing.T) {
	t.Parallel()

	keys := parseColons([]byte(sampleColons))
	expires := time.Unix(1860000000, 0).UTC()
	want := []Key{
		{
			Fingerprint: "0123456789ABCDEF0123456789ABCDEFAAAABBBB", KeyID: "AAAABBBBCCCCDDDD", Algorithm: "EdDSA ed25519",
			Length: 255, Created: time.Unix(1760000000, 0).UTC(), Expires: &expires,
			UserIDs: []string{"Backup Ops <ops@example.com>"}, SubkeyIDs: []string{"EEEEFFFF00001111"}, CanEncrypt: true,
			UnsupportedAlgorithms: []string{},
		},
		{
			Fingerprint: "9999999999999999999999999999999911112222", KeyID: "1111222233334444", Algorithm: "RSA",
			Length: 4096, Created: time.Unix(1500000000, 0).UTC(), UserIDs: []string{}, SubkeyIDs: []string{}, Revoked: true,
			UnsupportedAlgorithms: []string{},
		},
	}

	if !reflect.DeepEqual(keys, want) {
		t.Errorf("parseColons() = %+v, want %+v", keys, want)
	}
}

// kyberColonsGnuPG25 is how GnuPG 2.5 lists a brainpoolP384r1 key with a
// Kyber (ky1024_bp384) encryption subkey: a v5 subkey, so its fingerprint
// has 64 hex digits.
const kyberColonsGnuPG25 = `pub:-:384:19:D5738DA6755357F9:1796417333:::-:::scESC:::::brainpoolP384r1:23::0:
fpr:::::::::842C2F6879F26FD118097DFDD5738DA6755357F9:
uid:-::::1796417333::HASH::Backup <bck@example.com>::::::::::0:
sub:-:1024:8:95DD928DF586E35F:1796417333::::::e:::::ky1024_bp384:8 23:
fpr:::::::::95DD928DF586E35FB1F450156953D3F45AAAC9D58962A0446ABCB0AA12CFF0EC:
`

// kyberColonsGnuPG24 is the same key as GnuPG 2.4 lists it: not
// implementing Kyber, it marks the subkey invalid ("i") and the key as
// unable to encrypt (no "E").
const kyberColonsGnuPG24 = `pub:-:384:19:D5738DA6755357F9:1796417333:::-:::scSC:::::brainpoolP384r1:23::0:
fpr:::::::::842C2F6879F26FD118097DFDD5738DA6755357F9:
uid:-::::1796417333::HASH::Backup <bck@example.com>::::::::::0:
sub:i:0:8:95DD928DF586E35F:1796417333::::::e::::::8:
fpr:::::::::95DD928DF586E35FB1F450156953D3F45AAAC9D58962A0446ABCB0AA12CFF0EC:
`

func TestParseColonsKyber(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		colons      string
		canEncrypt  bool
		unsupported []string
	}{
		{name: "gnupg 2.5", colons: kyberColonsGnuPG25, canEncrypt: true, unsupported: []string{}},
		{name: "gnupg 2.4", colons: kyberColonsGnuPG24, canEncrypt: false, unsupported: []string{"Kyber"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			keys := parseColons([]byte(tt.colons))
			if len(keys) != 1 {
				t.Fatalf("parseColons() = %+v, want one key", keys)
			}

			key := keys[0]
			if key.Fingerprint != "842C2F6879F26FD118097DFDD5738DA6755357F9" || key.Algorithm != "ECDSA brainpoolP384r1" ||
				!reflect.DeepEqual(key.SubkeyIDs, []string{"95DD928DF586E35F"}) {
				t.Errorf("parseColons() = %+v", key)
			}

			if key.CanEncrypt != tt.canEncrypt || !reflect.DeepEqual(key.UnsupportedAlgorithms, tt.unsupported) {
				t.Errorf("parseColons() CanEncrypt = %v, UnsupportedAlgorithms = %v; want %v, %v",
					key.CanEncrypt, key.UnsupportedAlgorithms, tt.canEncrypt, tt.unsupported)
			}
		})
	}
}

func TestEmailOf(t *testing.T) {
	t.Parallel()

	for uid, want := range map[string]string{
		"Ops <Ops@Example.com>": "ops@example.com",
		"me@example.com":        "me@example.com",
		"No Email":              "",
	} {
		if got := emailOf(uid); got != want {
			t.Errorf("emailOf(%q) = %q, want %q", uid, got, want)
		}
	}
}

// genKey creates a fresh keyring holding one no-passphrase key for uid and
// returns it with that key's armored public key.
func genKey(t *testing.T, uid string) (*Keyring, string) {
	t.Helper()

	if _, err := exec.LookPath("gpg"); err != nil {
		t.Skip("gpg not found in PATH, skipping")
	}

	// Short path: gpg-agent's socket path must fit the kernel's limit.
	k := &Keyring{Bin: "gpg", Homedir: shortTempDir(t)}
	ctx := t.Context()

	if _, err := k.run(ctx, nil, "--passphrase", "", "--quick-gen-key", uid, "future-default", "default", "never"); err != nil {
		t.Skipf("generating a test key: %v", err)
	}

	armored, err := k.run(ctx, nil, "--armor", "--export", uid)
	if err != nil {
		t.Fatalf("exporting test key: %v", err)
	}

	t.Cleanup(func() {
		_ = exec.CommandContext(context.Background(), "gpgconf", "--homedir", k.Homedir, "--kill", "all").Run() //nolint:gosec // k.Homedir is this test's own temp dir
	})

	return k, string(armored)
}

func shortTempDir(t *testing.T) string {
	t.Helper()

	dir, err := makeShortTempDir()
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { _ = os.RemoveAll(dir) })

	return dir
}

// makeShortTempDir creates a directory with a short path under the OS temp
// directory: gpg-agent's socket (homedir + "/S.gpg-agent") must fit the
// kernel's sun_path limit (~104 bytes on macOS), which a t.TempDir() path
// can exceed.
func makeShortTempDir() (string, error) {
	return os.MkdirTemp("", "gbt-k-")
}

func TestImportAndList(t *testing.T) {
	t.Parallel()

	_, armored := genKey(t, "Ops <ops@example.com>")
	_, other := genKey(t, "Impostor <ops@example.com>")

	target := &Keyring{Bin: "gpg", Homedir: shortTempDir(t)}

	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()

	if keys, err := target.List(ctx); err != nil || len(keys) != 0 {
		t.Fatalf("List() on an empty keyring = %+v, %v", keys, err)
	}

	res, err := target.Import(ctx, armored)
	if err != nil || len(res.Fingerprints) != 1 || len(res.Warnings) != 0 {
		t.Fatalf("Import() = %+v, %v; want one key, no warnings", res, err)
	}

	keys, err := target.List(ctx)
	if err != nil || len(keys) != 1 || keys[0].Fingerprint != res.Fingerprints[0] || !keys[0].CanEncrypt {
		t.Fatalf("List() = %+v, %v", keys, err)
	}

	res, err = target.Import(ctx, other)
	if err != nil || len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "ops@example.com") {
		t.Errorf("Import(same email) = %+v, %v; want an ambiguity warning", res, err)
	}
}

func TestListSubkeyIDs(t *testing.T) {
	t.Parallel()

	k, _ := genKey(t, "Ops <ops@example.com>")

	keys, err := k.List(t.Context())
	if err != nil || len(keys) != 1 {
		t.Fatalf("List() = %+v, %v; want one key", keys, err)
	}

	// --quick-gen-key with the default usage adds one encryption subkey.
	if ids := keys[0].SubkeyIDs; len(ids) != 1 || len(ids[0]) != 16 || ids[0] == keys[0].KeyID {
		t.Errorf("List() subkey IDs = %v, want one 16-digit key ID other than the primary %s", ids, keys[0].KeyID)
	}
}

// TestListKyber checks that a Kyber (ML-KEM) key gpg generates is listed
// as able to encrypt and resolves as a recipient. It needs GnuPG 2.5+ and
// is skipped on older versions, which can't generate one.
func TestListKyber(t *testing.T) {
	t.Parallel()

	if _, err := exec.LookPath("gpg"); err != nil {
		t.Skip("gpg not found in PATH, skipping")
	}

	k := &Keyring{Bin: "gpg", Homedir: shortTempDir(t)}
	ctx := t.Context()

	t.Cleanup(func() {
		_ = exec.CommandContext(context.Background(), "gpgconf", "--homedir", k.Homedir, "--kill", "all").Run() //nolint:gosec // k.Homedir is this test's own temp dir
	})

	if _, err := k.run(ctx, nil, "--passphrase", "", "--quick-gen-key", "PQ <pq@example.com>", "pqc", "default", "never"); err != nil {
		t.Skipf("this gpg can't generate a Kyber key: %v", err)
	}

	keys, err := k.List(ctx)
	if err != nil || len(keys) != 1 {
		t.Fatalf("List() = %+v, %v; want one key", keys, err)
	}

	if !keys[0].CanEncrypt || len(keys[0].UnsupportedAlgorithms) != 0 || len(keys[0].SubkeyIDs) != 1 {
		t.Errorf("List() = %+v; want a key able to encrypt with one subkey", keys[0])
	}

	fprs, err := k.ResolveRecipients(ctx, []string{"pq@example.com"})
	if err != nil || !reflect.DeepEqual(fprs, []string{keys[0].Fingerprint}) {
		t.Errorf("ResolveRecipients() = %v, %v; want [%s]", fprs, err, keys[0].Fingerprint)
	}
}

// privateKeyBlock looks like an armored private key (split so it isn't
// mistaken for a real one by secret scanners).
const privateKeyBlock = "-----BEGIN PGP PRIVATE" + " KEY BLOCK-----\nx\n-----END PGP PRIVATE" + " KEY BLOCK-----"

func TestImportRejects(t *testing.T) {
	t.Parallel()

	k := &Keyring{Bin: "gpg", Homedir: t.TempDir()}

	for name, in := range map[string]string{
		"empty":   "  ",
		"private": privateKeyBlock,
		"garbage": "ssh-ed25519 AAAA...",
	} {
		if _, err := k.Import(t.Context(), in); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("%s: Import() error = %v, want ErrInvalidKey", name, err)
		}
	}
}
