# Passkey Login Implementation Plan

> **Supersedes** `docs/superpowers/plans/2026-11-16-passkey-login.md` (the parked PHP plan, deleted on 06.12.2026; it is in the Git history). Its rules are carried over in the design §2.

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Sign in to the dashboard with a passkey (Face ID on the iPhone and in the Home-Screen app, Windows Hello in Chrome/Edge) for both accounts; the password stays as the fallback.

**Architecture:** A small, self-written WebAuthn subset in a pure package `internal/webauthn` (CBOR reader, COSE keys ES256/RS256, authenticatorData/clientData parsing, registration and assertion verification as ordered lists of named checks). Challenges are server-signed, single-use tokens (`internal/web/challenge.go`). Credentials live in their own document `passkeys.json` with its own schema and its own writer (`internal/store/passkeys.go`), so `state.json` stays schema 1 and `deploy.sh` can still roll back. Login endpoints are new `action`s of `index.php`; management is four rows in the ONE access table of `dashboard_api.php`. A classic script `web/assets/app/passkey.js` drives `navigator.credentials` on the login page and in Settings → Konto → Passkeys.

**Tech Stack:** Go 1.27 stdlib (`crypto/ecdsa`, `crypto/rsa`, `crypto/x509`, `crypto/hmac`), no new module; Node 24 tests with `node:crypto`; Preact/htm classic scripts; Chrome CDP virtual authenticator.

**Spec:** `docs/superpowers/specs/2026-12-06-passkey-login-design.md` (German; section numbers below are from it). Binding background: `CLAUDE.md`.

## Global Constraints

- No new Go module. Allowed: stdlib, `golang.org/x/crypto`, `x/sys`, `x/term`, `BurntSushi/toml`; build `-mod=vendor`, `CGO_ENABLED=0`.
- RP ID and expected origin come only from `public_base_url` via `cfg.PasskeyRP()` (design §9): `https://<name>[:port]`, or `http://localhost[:port]`; never an IP, never the `Host` header.
- Algorithms: ES256 (`-7`) and RS256 (`-257`, modulus 2048–4096 bit, e = 65537). Attestation format `none` only. `userVerification: "required"`, `residentKey: "required"`, `timeout: 120000`.
- Challenge token: 42 bytes = version `0x01` ‖ purpose (`'L'` login, `'R'` register) ‖ expiry (8 B, Unix s, big endian) ‖ nonce (16 B) ‖ first 16 B of HMAC-SHA256(process key, bytes 0–25 ‖ binding). TTL 300 s. Consumed only on success. At most 10 000 consumed entries.
- Passkey login: `Sec-Fetch-Site` rule, `login` throttle counted BEFORE verification, no password slot, same session/auth_stamp/device pass/`OnLogin` as password login, 1 s pause and `OnLockout` on failure. Responses never name the failed check.
- Registration needs a logged-in session, CSRF AND the account's current password (through the password slots and the `login` throttle).
- Limits: 20 passkeys per account (valid + invalid); label = `model.ValidLabel` (1–40 chars); credential ID 16–1023 bytes; form fields (decoded): `id` ≤ 1023, `user_handle` ≤ 64, `client_data` ≤ 4096, `authenticator_data` ≤ 2048, `signature` ≤ 1024, `attestation_object` ≤ 8192 bytes.
- CBOR: definite lengths only, depth ≤ 4, ≤ 64 entries per array/map, no tags, no floats, simple values only false/true/null, no duplicate map keys, text must be UTF-8.
- Storage: `passkeys.json` schema 1, own writer, deadline 5 s for UI changes; missing = empty; unreadable/broken/newer = left untouched and passkeys off for this run; nothing written in Notbetrieb; `sessions.json` goes to schema 2 (`passkey_id`), `state.json`/`runtime.json`/`recipients.rescue.json` stay schema 1.
- Admin sees/deletes passkeys of both accounts; read-only sees/deletes only read-only ones (foreign id → 404 `not_found`).
- History events `passkey_added`, `passkey_removed`: category `system`, admin-only, fields `by`, `account`, `label`, `credential` (first 6 chars + `…`). Notify kind `passkey_changed`, default ON, level passive, ASCII text.
- `fw-alarm health` stays healthy when `passkeys.json` is unreadable (hint only); new lines `passkeys=` and `passkey_rp=`.
- German comments with umlauts, English identifiers; visible texts German, „die Box“, „Server“ (never „NAS“); Bark texts ASCII; CSP unchanged (no inline script/style, no `style=`).
- Commits go directly to `main` (no branches), German messages, ending with the session's attribution trailer.
- Every Go task ends green on `bash tools/check-go.sh`; every task touching HTTP ends green on `bash tools/test-go.sh` (all backend tests); frontend tasks on `node --test "tests/dashboard/*.test.mjs"`.

## Review Focus

1. **Options went stale on the login page** (page open > 240 s, then tap) — Safari may refuse `get()` after the refetch; expected: message „Bitte noch einmal tippen.“ and fresh options ready, a second tap works. Test: Task 16 `stale options refetch and ask for a second tap`.
2. **Password changed, then the same iPhone registers again** — the old passkey is invalid; `excludeCredentials` must not list it, else iOS refuses with InvalidStateError. Test: Task 15 `excludeCredentials lists only valid passkeys`.
3. **Rollback by `deploy.sh` after passkeys were used** — `state.json` must still be schema 1 so the previous binary starts normally. Test: Task 15 (`go-passkey.test.mjs`) `state.json stays schema 1 after passkey use`.
4. **`public_base_url` differs in case, port or trailing path from what the browser sends** — normalised origin must match the browser's serialisation; a mismatch must be visible to the admin. Tests: Task 3 normalisation table; Task 11 health line `passkey_rp=`.
5. **A colleague on the shared read-only account deletes the admin's passkey or one of another account** — must be 404 and nothing removed. Test: Task 15 `readonly cannot see or delete admin passkeys`.

---

## File Structure

| Path | Responsibility |
|---|---|
| `internal/model/decode.go`, `state.go`, `runtime.go`, `sessions.go`, `rescue.go` | per-document schema constants; `Session.PasskeyID` |
| `internal/model/passkeys.go` (+ `_test`) | `Passkeys` document, strict decode, `Validate`, pure rules, `MaskCredential`, event names |
| `internal/store/migrate.go`, `open.go` | sessions migration 1→2; `passkeys.json` as trace |
| `internal/store/passkeys.go` (+ `_test`) | open/read rules, `Passkeys()`, `UpdatePasskeys` with own writer slot |
| `internal/config/config.go`, `write.go` (+ `server/config.example.toml`) | `PasskeyRP()`, hint, explanation |
| `internal/webauthn/cbor.go`, `cose.go`, `authdata.go`, `clientdata.go`, `checks.go`, `register.go`, `assert.go` (+ tests, `fuzz_test.go`, `testdata/`) | the WebAuthn subset |
| `internal/webauthn/webauthntest/` | Go software authenticator for tests of `webauthn`, `web`, `dashapi` |
| `internal/web/challenge.go` | challenge tokens and consumed set |
| `internal/web/login.go`, `session.go`, `verify.go` | `finishLogin`, `CheckAccountPassword`, session binding |
| `internal/web/passkey.go` | `index.php` actions `passkey_options`, `passkey_login`; registration helpers for dashapi |
| `internal/web/pages.go`, `templates/login.html`, `testdata/` | login page button, meta, script |
| `internal/dashapi/actions.go`, `passkeys.go` | four actions |
| `internal/logview/events.go`, `testdata/events.golden.json` | two events |
| `internal/notify/types.go`, `login.go`, `passkey.go`, `testdata/tables.golden.json` | kind `passkey_changed`, „per Passkey“ |
| `internal/control/server.go`, `internal/app/serve.go`, `checkstate.go` | health lines, wiring, `check-state --list` |
| `web/assets/app/passkey.js` | `FW.passkey` |
| `web/assets/app/store.js`, `view-settings.js`, `logic.js`, `app.css` | settings page, log texts |
| `tests/backend/webauthn-soft.mjs` | Node software authenticator + CBOR writer |
| `tests/backend/dashboard-passkey.test.mjs`, `go-passkey.test.mjs`, `harness-go.mjs` | black-box tests |
| `tests/backend/record-passkey.mjs` | recorder for real-device fixtures |
| `tests/dashboard/passkey.test.mjs`, `e2e/cdp.mjs`, `e2e/scenarios/passkey.mjs` | frontend unit + Chrome scenario |

---

### Task 1: Schema number per document (no behaviour change)

**Files:**
- Modify: `internal/model/decode.go`, `state.go`, `runtime.go`, `sessions.go`, `rescue.go`, `internal/store/open.go`, `volatile_open.go`, `bump.go`, `migrate.go`
- Test: `internal/model/decode_test.go`, `internal/store/open_test.go`

**Interfaces:**
- Produces: constants `model.StateSchema = 1`, `model.RuntimeSchema = 1`, `model.SessionsSchema = 1` (2 in Task 2), `model.RescueSchema = 1`; `model.Schema` is removed. `type SchemaError struct{ Found, Want int }` (message `Feld "schema": <Found> statt <Want>`). `decodeStrict(data []byte, v any, want int) error`. In store: `decodeDoc[T](raw, decode, table, want int)`.

- [ ] **Step 1: Write the failing tests** — `TestSchemaErrorNamesWant` (a runtime document with `"schema": 7` → `*SchemaError{Found:7, Want:RuntimeSchema}`, message contains `7 statt 1`); `TestEachDocumentChecksItsOwnSchema` (for each of `DecodeState`, `DecodeRuntime`, `DecodeSessions` with `"schema": 99` the `SchemaError.Want` is that document's own constant).
- [ ] **Step 2: Run** `go test ./internal/model -run 'TestSchemaError|TestEachDocument'` — expected FAIL (no field `Want`).
- [ ] **Step 3: Implement** the constants and signatures above; replace every `model.Schema` (4 non-test uses plus tests).
- [ ] **Step 4: Run** `bash tools/check-go.sh` — expected PASS, `go test ./...` unchanged otherwise.
- [ ] **Step 5: Commit** — `git commit -m "Ablage: Schema-Nummer je Dokument"`

### Task 2: Sessions schema 2 with `passkey_id`

**Files:**
- Modify: `internal/model/sessions.go`, `internal/store/migrate.go`, `tests/backend/harness-go.mjs` (`emptySessions` → schema 2), any test writing a schema-1 sessions document
- Test: `internal/store/migrate_test.go` (create), `internal/store/open_test.go`, `tests/backend/go-session.test.mjs`

**Interfaces:**
- Produces: `model.Session.PasskeyID string \`json:"passkey_id"\`` (`""` = password login); `model.SessionsSchema = 2`; `sessionsMigrations[1]` adds `"passkey_id": ""` to every entry and sets `schema` 2 (field order otherwise kept, via `json.RawMessage` maps).

- [ ] **Step 1: Write the failing tests** — `TestSessionsMigrationOneToTwo`: schema-1 bytes with two sessions → `DecodeSessions(lifted)` ok, both `PasskeyID == ""`, all other fields equal. `TestOpenKeepsSchemaOneSessions` (open_test): a data dir with schema-1 `sessions.json` → `info.SessionsDiscarded == false`, sessions present, after `Flush` the file has `"schema": 2`. Backend: `go-session.test.mjs` case `Sitzung aus sessions.json Schema 1 bleibt angemeldet` (log in, stop server, rewrite file to schema 1 without `passkey_id`, start, `status` → 200).
- [ ] **Step 2: Run** `go test ./internal/store -run 'Migration|SchemaOne'` — expected FAIL.
- [ ] **Step 3: Implement** field, constant, migration; update harness `emptySessions`.
- [ ] **Step 4: Run** `bash tools/check-go.sh && bash tools/test-go.sh tests/backend/go-session.test.mjs tests/backend/go-storage.test.mjs tests/backend/go-driver.test.mjs` — expected PASS.
- [ ] **Step 5: Commit** — `git commit -m "Sitzungen: passkey_id, sessions.json auf Schema 2"`

### Task 3: RP from `public_base_url`

**Files:**
- Modify: `internal/config/config.go`, `internal/config/write.go`, `server/config.example.toml` (regenerated)
- Test: `internal/config/config_test.go`

**Interfaces:**
- Produces: `type PasskeyRP struct{ ID, Origin string }`; `func (c *Config) PasskeyRP() (PasskeyRP, bool)`. Hint text (in `Warnings`) when `PublicBaseURL != ""` and not usable: `public_base_url „<wert>“ taugt nicht für Passkeys (nur https://<Name> oder http://localhost) – Anmelden mit Passkey ist aus`.

- [ ] **Step 1: Write the failing test** `TestPasskeyRP` (table):

```go
{"https://alarm.tunero.dev/", "alarm.tunero.dev", "https://alarm.tunero.dev", true},
{"https://Alarm.Tunero.DEV:443/x?y#z", "alarm.tunero.dev", "https://alarm.tunero.dev", true},
{"https://h.example:8443", "h.example", "https://h.example:8443", true},
{"http://localhost:8787/", "localhost", "http://localhost:8787", true},
{"http://example.com", "", "", false},
{"http://127.0.0.1:8787", "", "", false},
{"https://192.0.2.1", "", "", false},
{"https://[::1]:8443", "", "", false},
{"https://user:pw@h.example", "", "", false},
{"ftp://h.example", "", "", false},
{"", "", "", false},
```
plus `TestPasskeyRPHint` (unusable non-empty → exactly one hint containing `Passkeys`; empty → no passkey hint).
- [ ] **Step 2: Run** `go test ./internal/config -run PasskeyRP` — FAIL.
- [ ] **Step 3: Implement** with `net/url`, `netip.ParseAddr` to reject IPs, lowercase host, drop default port (443 for https, 80 for http). Extend the `public_base_url` explanation in `config.Write`: passkeys are bound to exactly this address; changing it invalidates all passkeys.
- [ ] **Step 4: Regenerate** `FW_WRITE_EXAMPLE=1 go test ./internal/config -run TestExampleIsWriteOutput`, then `bash tools/check-go.sh` — PASS.
- [ ] **Step 5: Commit** — `git commit -m "Konfiguration: RP für Passkeys aus public_base_url"`

### Task 4: CBOR reader

**Files:**
- Create: `internal/webauthn/doc.go` (package comment: scope, design §4/§6), `internal/webauthn/cbor.go`, `internal/webauthn/cbor_test.go`, `internal/webauthn/fuzz_test.go`

**Interfaces:**
- Produces:
```go
type Kind uint8 // KindUint, KindNeg, KindBytes, KindText, KindArray, KindMap, KindBool, KindNull
type Value struct { Kind Kind; N uint64; Bytes []byte; Text string; Items []Value; Pairs []Pair; Bool bool }
type Pair struct{ Key, Val Value }
func decodeCBOR(b []byte) (v Value, rest []byte, err error) // one item; rest = bytes after it
func (v Value) Int() (int64, bool)                        // Uint/Neg in int64 range (Neg: -1-N)
func (v Value) Get(label int64) (Value, bool)             // map with integer keys
func (v Value) GetText(key string) (Value, bool)          // map with text keys
```

- [ ] **Step 1: Write the failing tests** — `TestCBORValid` (hex → Value: `00`, `17`, `1818`, `20` (−1), `3901 00` (−257), `40`, `4401020304`, `60`, `6161`, `80`, `83010203`, `a0`, `a26161 01 6162 02`, `a2 01 02 03 26`, `f4`, `f5`, `f6`; rest returned for `0102` → value 1, rest `02`); `TestCBORRejects` with one case each: indefinite length (`5f`, `9f`, `bf`), reserved info 28–30, tag (`c0 00`), float (`f9 0000`, `fa…`, `fb…`), simple other than 20–22 (`e0`, `f7`), truncated argument (`19 01`), byte string longer than input (`45 01`), invalid UTF-8 text (`61 ff`), depth 5 (`81818181 81 00`), 65 array items, duplicate map key (`a2 01 00 01 00`), negative beyond int64 for `Int()` (`3b ffffffffffffffff` decodes but `Int()` false).
- [ ] **Step 2: Run** `go test ./internal/webauthn -run CBOR` — FAIL (package missing).
- [ ] **Step 3: Implement** `decodeCBOR` as a recursive reader with a depth counter; every length checked against remaining input before allocating.
- [ ] **Step 4: Add** `FuzzCBOR` (seed: every valid case above; property: no panic; on success `len(rest) <= len(in)` and re-decoding `in[:len(in)-len(rest)]` gives `rest == nil`). Run `go test ./internal/webauthn -run 'CBOR' && go test ./internal/webauthn -fuzz=FuzzCBOR -fuzztime=60s` — PASS.
- [ ] **Step 5: Commit** — `git commit -m "WebAuthn: CBOR-Leser für Attestierung und COSE"`

### Task 5: COSE keys and SPKI

**Files:**
- Create: `internal/webauthn/cose.go`, `internal/webauthn/cose_test.go`; extend `fuzz_test.go`

**Interfaces:**
- Consumes: `Value` (Task 4).
- Produces:
```go
const (AlgES256 = -7; AlgRS256 = -257)
type PublicKey struct { Alg int; Key crypto.PublicKey } // *ecdsa.PublicKey or *rsa.PublicKey
func parseCOSEKey(v Value) (PublicKey, error)
func (k PublicKey) SPKI() []byte                       // x509.MarshalPKIXPublicKey
func ParseSPKI(alg int, der []byte) (PublicKey, error)  // same rules as parseCOSEKey
func (k PublicKey) Verify(signed, sig []byte) bool      // ES256: ecdsa.VerifyASN1 on SHA-256; RS256: rsa.VerifyPKCS1v15 SHA-256
```
- Rules: ES256 = kty 2, alg −7, crv 1, x and y exactly 32 bytes, point valid (`ecdsa.ParseUncompressedPublicKey(elliptic.P256(), 0x04‖x‖y)`); RS256 = kty 3, alg −257, n 256–512 bytes with top bit set (2048–4096 bit), e = `01 00 01`. Missing alg, alg/kty mismatch, other kty (1 = OKP/EdDSA) → error. Unknown extra labels are ignored.

- [ ] **Step 1: Write the failing tests** — keys generated in the test (`ecdsa.GenerateKey(elliptic.P256())`, `rsa.GenerateKey(2048)`), COSE maps built with a small test-only CBOR writer in `cose_test.go`. Cases: valid ES256 and RS256 round trip (`ParseSPKI(alg, k.SPKI())` equals; `Verify` true on a real signature, false on a flipped bit); rejects: kty 2 with alg −257, crv 2, x 31 bytes, y off curve, RSA 1024, RSA e = 3, alg missing, kty 1 with alg −8, `ParseSPKI(-7, rsaSPKI)`.
- [ ] **Step 2: Run** `go test ./internal/webauthn -run COSE` — FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Add** `FuzzCOSEKey` (input = CBOR bytes; no panic; success implies `ParseSPKI(alg, SPKI())` succeeds). Run tests + `-fuzz=FuzzCOSEKey -fuzztime=60s` — PASS.
- [ ] **Step 5: Commit** — `git commit -m "WebAuthn: COSE-Schlüssel ES256/RS256"`

### Task 6: authenticatorData and clientDataJSON

**Files:**
- Create: `internal/webauthn/authdata.go`, `internal/webauthn/clientdata.go`, `internal/webauthn/checks.go` (CheckError), tests; extend `fuzz_test.go`

**Interfaces:**
- Produces:
```go
type CheckError struct{ Check string }            // Error(): "WebAuthn-Prüfung <Check> nicht bestanden"
func CheckName(err error) string                   // "" if not a CheckError
const (flagUP = 0x01; flagUV = 0x04; flagBE = 0x08; flagBS = 0x10; flagAT = 0x40; flagED = 0x80)
type authData struct { raw []byte; rpIDHash [32]byte; flags byte; signCount uint32; credID []byte; key *PublicKey }
func parseAuthData(b []byte, attested bool) (authData, error) // CheckError "authDataParse" or "attestedData"
type clientData struct { Type, Challenge, Origin string; CrossOrigin *bool; TopOrigin *string }
func parseClientData(b []byte) (clientData, error)            // CheckError "clientDataParse"
```
- Rules: ≥ 37 bytes; `attested` ⇒ AT set and AAGUID(16) ‖ len(2, BE) ‖ credID ‖ one COSE map; not `attested` ⇒ AT must be clear; ED ⇒ exactly one CBOR map follows; any other trailing byte → error. Client data: valid UTF-8, ≤ 4096 bytes, JSON object, `type`/`challenge`/`origin` strings present; unknown members ignored.

- [ ] **Step 1: Write the failing tests** — `TestParseAuthData` (valid assertion form, valid attested form with ES256 key, ED with extension map, rejects: 36 bytes, AT set in assertion, AT clear in registration, credID length beyond input, trailing byte, ED without map, two maps); `TestParseClientData` (valid Chrome-style JSON, valid with `"other_keys_can_be_added_here"`, rejects: invalid UTF-8, 4097 bytes, array, missing origin, `challenge` as number).
- [ ] **Step 2: Run** — FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Add** `FuzzAuthData` (both modes; no panic; success ⇒ `len(raw) >= 37`). Run tests + `-fuzz=FuzzAuthData -fuzztime=60s` — PASS.
- [ ] **Step 5: Commit** — `git commit -m "WebAuthn: authenticatorData und clientDataJSON lesen"`

### Task 7: Registration (§7.1) and the software authenticator

**Files:**
- Create: `internal/webauthn/register.go`, `internal/webauthn/register_test.go`, `internal/webauthn/webauthntest/authenticator.go`, `internal/webauthn/spec_test.go`

**Interfaces:**
- Consumes: Tasks 4–6.
- Produces:
```go
type RP struct{ ID, Origin string }
type RegistrationInput struct{ ClientDataJSON, AttestationObject []byte }
type RegistrationExpect struct {
    RP              RP
    ChallengeOK     func(challenge string) bool // token check without consuming
    CredentialTaken func(credID []byte) bool
}
type Registration struct {
    CredentialID []byte; Alg int; PublicKeySPKI []byte; SignCount uint32
    BackupEligible, BackupState bool; Challenge string
}
func VerifyRegistration(in RegistrationInput, exp RegistrationExpect) (Registration, error)
var registrationChecks []check  // ordered, names exactly as design §6.1
type check struct{ name string; run func(*regState) error }
func verifyRegistration(in RegistrationInput, exp RegistrationExpect, skip string) (Registration, error) // skip only from tests
```
  Check names in order: `clientDataParse`*, `clientDataType`, `challenge`, `origin`, `crossOrigin`, `attestationParse`*, `attestationFormat`, `attestationStatement`, `authDataParse`*, `attestedData`*, `rpIDHash`, `userPresent`, `userVerified`, `backupFlags`, `algAllowed`, `credentialIDLength`, `credentialIDUnique` (* = structural, not skippable).
- Produces (test helper package, imported only from `_test.go` files):
```go
type Authenticator struct{ /* key, alg, credID, handle, counter, flags */ }
func New(alg int) *Authenticator
func (a *Authenticator) Register(rp webauthn.RP, challenge string, mut ...Mutation) webauthn.RegistrationInput
func (a *Authenticator) Assert(rp webauthn.RP, challenge string, handle []byte, mut ...Mutation) webauthn.AssertionInput
type Mutation func(*Parts) // Parts exposes ClientData map, Flags, RPIDHash, SignCount, Fmt, AttStmt, CredID, Signature, Trailing for tests to break exactly one thing
```

- [ ] **Step 1: Write the failing tests** — `TestRegistrationOK` (ES256 and RS256, fields of `Registration` as built); `TestRegistrationRejects` (one row per check name, each built with ONE `Mutation`: type `webauthn.get`, challenge not accepted, origin `https://evil.example`, `crossOrigin: true`, `topOrigin` present, fmt `packed`, attStmt `{"x":1}`, rpIdHash of `other.example`, UP clear, UV clear, BE=0/BS=1, alg −8 key, credID 15 bytes and 1024 bytes, `CredentialTaken` true; plus structural: garbage clientData, attestationObject with extra key, authData 36 bytes) asserting `CheckName(err)` equals the row's name.
- [ ] **Step 2: Write** `TestEveryCheckIsLoadBearing` (registration half): for every non-structural name in `registrationChecks` there is a row in the reject table; `verifyRegistration(in, exp, "")` fails with that name and `verifyRegistration(in, exp, name)` succeeds. And `TestSpecStepsMapped` in `spec_test.go`: a table of every §7.1 step text (design §6.1) → check name or `"entfällt: <Grund>"`; every named check exists in `registrationChecks`, every check appears in the table.
- [ ] **Step 3: Run** `go test ./internal/webauthn -run 'Registration|LoadBearing|SpecSteps'` — FAIL.
- [ ] **Step 4: Implement** `VerifyRegistration` as a loop over `registrationChecks`; rpIdHash compare with `subtle.ConstantTimeCompare`; `Registration.Challenge` = the clientData challenge (the caller consumes it).
- [ ] **Step 5: Run** `bash tools/check-go.sh` — PASS.
- [ ] **Step 6: Commit** — `git commit -m "WebAuthn: Anlage prüfen (§7.1), Software-Authenticator für Tests"`

### Task 8: Assertion (§7.2)

**Files:**
- Create: `internal/webauthn/assert.go`, `internal/webauthn/assert_test.go`; extend `spec_test.go`, `fuzz_test.go`, `register_test.go` (load-bearing test covers both lists)

**Interfaces:**
- Produces:
```go
type AssertionInput struct{ CredentialID, ClientDataJSON, AuthenticatorData, Signature, UserHandle []byte }
type StoredCredential struct {
    Alg int; PublicKeySPKI []byte; SignCount uint32; BackupEligible bool
    UserHandle []byte; Valid bool // Valid = auth_stamp still matches (decided by the caller)
}
type AssertionExpect struct {
    RP          RP
    ChallengeOK func(challenge string) bool
    Lookup      func(credID []byte) (StoredCredential, bool)
}
type Assertion struct{ SignCount uint32; BackupState bool; Challenge string }
func VerifyAssertion(in AssertionInput, exp AssertionExpect) (Assertion, error)
var assertionChecks []check
```
  Names in order: `inputSize`, `credentialKnown`, `userHandle`, `credentialValid`, `clientDataParse`*, `clientDataType`, `challenge`, `origin`, `crossOrigin`, `authDataParse`*, `rpIDHash`, `userPresent`, `userVerified`, `backupFlags`, `signature`, `signCount`. `inputSize` enforces the field limits from Global Constraints and a non-empty user handle. `backupFlags` here also requires BE == `StoredCredential.BackupEligible`. `signCount`: ok if stored == 0 and new == 0, else new > stored.

- [ ] **Step 1: Write the failing tests** — `TestAssertionOK` (ES256, RS256; counter 0/0 ok; counter 5 → 6 ok); `TestAssertionRejects` one row per name (oversize signature, unknown credID, handle of the other account, `Valid` false, type `webauthn.create`, foreign challenge, origin with other port, `crossOrigin: true`, rpIdHash of `other.example`, UP clear, UV clear, BE flipped vs stored, signature by another key, counter 6 → 6 and 6 → 0); extend `TestEveryCheckIsLoadBearing` and `TestSpecStepsMapped` (§7.2 table from design §6.2).
- [ ] **Step 2: Run** — FAIL.
- [ ] **Step 3: Implement**; the signed message is `authData.raw ‖ sha256(clientDataJSON)`; user handle compare in constant time.
- [ ] **Step 4: Add** `FuzzVerifyAssertion` (fixed stored ES256 key; fuzz all five fields; property: no panic and never `err == nil`). Run tests + `-fuzz=FuzzVerifyAssertion -fuzztime=60s` — PASS. Then `bash tools/check-go.sh`.
- [ ] **Step 5: Commit** — `git commit -m "WebAuthn: Anmeldung prüfen (§7.2)"`

### Task 9: Challenge tokens

**Files:**
- Create: `internal/web/challenge.go`, `internal/web/challenge_test.go`

**Interfaces:**
- Produces:
```go
type challengePurpose byte
const (purposeLogin challengePurpose = 'L'; purposeRegister challengePurpose = 'R')
const (challengeTTL = 300 * time.Second; maxConsumed = 10000)
func challengesFor(c *core.Core) *challenges // one per Core, like slotsFor; key from crypto/rand on first use
func (ch *challenges) issue(p challengePurpose, binding string, now time.Time) string // base64url (RawURL)
func (ch *challenges) valid(token string, p challengePurpose, binding string, now time.Time) bool
func (ch *challenges) consume(token string, now time.Time) bool // false: already consumed, set full, or invalid shape
```
  `valid` = exact length, version 1, purpose, MAC (`hmac.Equal`), `now < expiry`, not consumed. Registration binding = `sessionKey + "\n" + role`; login binding = `""`.

- [ ] **Step 1: Write the failing tests** — round trip; wrong purpose; wrong binding; `now == expiry` invalid, `expiry-1s` valid; each byte flipped in turn → invalid; another `challenges` (other key) → invalid; non-base64, 41 and 43 bytes → invalid; `consume` twice → second false and `valid` false afterwards; expired entries pruned on `consume` (map size); 10 000 consumed → next `consume` false.
- [ ] **Step 2–4:** run (FAIL), implement, run `go test ./internal/web -run Challenge` (PASS).
- [ ] **Step 5: Commit** — `git commit -m "Anmeldung: Challenges als unterschriebene Einmal-Tokens"`

### Task 10: The `Passkeys` document

**Files:**
- Create: `internal/model/passkeys.go`, `internal/model/passkeys_test.go`
- Modify: `internal/model/entry.go` (`EvPasskeyAdded = "passkey_added"`, `EvPasskeyRemoved = "passkey_removed"`, both in `AllEvents`)

**Interfaces:**
- Produces:
```go
const (PasskeysSchema = 1; MaxPasskeysPerAccount = 20)
type Passkeys struct {
    Schema   int                       `json:"schema"`
    Accounts map[string]PasskeyAccount `json:"accounts"` // "admin" | "readonly"
    Entries  []Passkey                 `json:"entries"`
}
type PasskeyAccount struct{ Handle string `json:"handle"` } // base64url, 32 bytes
type Passkey struct {
    ID, Role, User, Label, CredentialID string // json: id, role, user, label, credential_id (base64url)
    Alg int; PublicKey string                  // alg, public_key (SPKI base64url)
    SignCount int64; BackupEligible, BackupState bool
    AuthStamp string; CreatedAt, LastUsedAt int64
    AttestationObject, ClientDataJSON string   // attestation_object, client_data_json (base64url)
}
var (ErrPasskeyExists, ErrPasskeyLimit, ErrPasskeyNotFound error)
func NewPasskeys() *Passkeys
func DecodePasskeys(data []byte) (*Passkeys, error) // strict (decodeStrict with PasskeysSchema) + Validate
func (p *Passkeys) Clone() *Passkeys
func (p *Passkeys) MarshalJSON() ([]byte, error)    // never null for map/list
func (p *Passkeys) Validate() error                 // unique id, unique credential_id, role valid, alg -7/-257, label ValidLabel, ≤20 per role, handle exists for every role with entries, sign_count 0..2^32-1
func (p *Passkeys) EnsureHandle(role string, random []byte) string
func (p *Passkeys) Add(e Passkey) error
func (p *Passkeys) Remove(id string) (Passkey, error)
func (p *Passkeys) ByID(id string) (Passkey, bool)
func (p *Passkeys) ByCredential(credID string) (Passkey, bool)
func (p *Passkeys) Touch(id string, signCount uint32, backupState bool, at int64) bool // sign_count = max(old,new); false = no such entry
func NewPasskeyID() string           // 16 hex chars from crypto/rand
func MaskCredential(b64 string) string // first 6 chars + "…" (shorter: "…")
```
  Field order and JSON names exactly as in design §8.1; every field always written (no `omitempty`).

- [ ] **Step 1: Write the failing tests** — decode round trip; strict decode rejects missing field, unknown field, schema 2 (`SchemaError{2,1}`); `Validate` one case per rule; `Add` duplicate credential across roles → `ErrPasskeyExists`, 21st of a role → `ErrPasskeyLimit` (other role unaffected); `Remove` unknown → `ErrPasskeyNotFound`; `Touch` keeps the larger count; `Clone` deep (mutate clone, original unchanged – same style as `clone_test.go`); `MaskCredential("abcdefgh")=="abcdef…"`.
- [ ] **Step 2–4:** run (FAIL), implement, `go test ./internal/model` (PASS).
- [ ] **Step 5: Commit** — `git commit -m "Passkeys: Dokument und reine Regeln"`

### Task 11: `passkeys.json` in the store, health and check-state

**Files:**
- Create: `internal/store/passkeys.go`, `internal/store/passkeys_test.go`
- Modify: `internal/store/store.go` (fields), `open.go` (`openPasskeys` after `openState`; `isTrace` gets `passkeys.json`), `flush.go` (Close waits for pending passkey saves), `internal/control/server.go` (`Health.Passkeys`, `Health.PasskeyRP`), `internal/app/serve.go` (fill them), `internal/app/checkstate.go` (`--list` prints passkeys)
- Test: `internal/store/passkeys_test.go`, `internal/control` health test, `internal/app/checkstate_test.go`

**Interfaces:**
- Consumes: `model.Passkeys` (Task 10), `PasskeyRP` (Task 3).
- Produces:
```go
var ErrPasskeysOff = errors.New("passkeys.json nicht lesbar – Passkeys für diesen Lauf aus")
func (s *Store) Passkeys() (*model.Passkeys, bool) // snapshot, never nil; false = unreadable/broken/newer this run
func (s *Store) UpdatePasskeys(ctx context.Context, fn func(d *model.Passkeys) error, after func(p *model.Passkeys)) error
// StartInfo: PasskeysOff bool, PasskeysCause string
```
  `UpdatePasskeys` semantics = `UpdateThen` (design §8.1): own slot channel, clone → fn (error returned unchanged, nothing saved) → `Validate` (`ErrInvalid`) → save in own goroutine with `<file>.tmp`, fsync, read back + compare, rename, dir fsync → swap pointer → `after` exactly once (also when saved after the deadline: `ErrLate`); `ErrDropped` if the deadline passed before the slot; `ErrEmergency` in Notbetrieb; `ErrPasskeysOff` when off. Never holds `slot` (state writer) or `hist.mu`.
  Health lines: `passkeys=<count>` | `passkeys=unreadable`; `passkey_rp=<rp id>` | `passkey_rp=aus`; when unreadable a `hint=passkeys.json nicht lesbar – Anmelden mit Passkey ist aus (Passwort geht)`. `Health.OK()` unchanged.
  `check-state --list` adds one line per passkey: `passkey konto=<admin|readonly> name=<OneLine label> angelegt=<date> zuletzt=<date|nie> gueltig=<ja|nein>` (validity against `--config`; never IDs or keys).

- [ ] **Step 1: Write the failing tests** (`passkeys_test.go`, using the existing fake FS helpers in `helpers_test.go`/`faults_test.go`):
  - missing file → empty, `ok`; after an `UpdatePasskeys` the file exists and decodes;
  - broken bytes, schema 2, read error → `ok == false`, file bytes identical after `Open`+`Close`, `UpdatePasskeys` → `ErrPasskeysOff`;
  - hanging write of `passkeys.json` does not delay `Store.Update` of `state.json` (and vice versa);
  - deadline passes during the save → `ErrLate`, `after` runs once when the save lands, pointer updated;
  - fn error → nothing saved, `after` not run; `Validate` violation → `ErrInvalid`;
  - Notbetrieb (unreadable `state.json`, readable `passkeys.json`) → `Passkeys()` ok with entries, `UpdatePasskeys` → `ErrEmergency`, file untouched;
  - `passkeys.json` alone in an otherwise empty dir → start is Notbetrieb (trace), not fresh.
- [ ] **Step 2: Run** `go test ./internal/store -run Passkey` — FAIL.
- [ ] **Step 3: Implement** store part; then health lines (test: `Health.Text()` contains both lines; unreadable adds the hint and `OK()` stays true) and `check-state --list` (test with a fixture data dir: lines present, no `credential`/`public_key` text in output).
- [ ] **Step 4: Run** `bash tools/check-go.sh` — PASS.
- [ ] **Step 5: Commit** — `git commit -m "Ablage: passkeys.json mit eigenem Schreiber, health und check-state"`

### Task 12: Shared login tail and session binding

**Files:**
- Modify: `internal/web/login.go`, `internal/web/session.go`, `internal/app/serve.go`, `internal/notify/login.go`
- Test: `internal/web/login_test.go`, `internal/web/session_test.go`, `internal/notify/notify_test.go`

**Interfaces:**
- Consumes: `Store.Passkeys()` (Task 11), `Session.PasskeyID` (Task 2).
- Produces:
```go
// login.go
type PasswordResult int // PasswordOK, PasswordFailed, PasswordBlocked, PasswordBusy
func CheckAccountPassword(c *core.Core, r *http.Request, role, password string) PasswordResult
    // the session's own account: Sec-Fetch-Site not checked here (dashapi has CSRF); throttleBlocked →
    // slots (with device passes) → ThrottleHit → one verifyPassword → failure: OnLockout at limit, 1 s pause.
    // Success clears nothing (the user is already logged in); a failure counts like a failed login.
func finishLogin(c *core.Core, w http.ResponseWriter, r *http.Request, cfg *config.Config,
    user, role, ip, who string, hit Hit, passes []devicePass, passkeyID string)
var OnLogin func(c *core.Core, role, user, ip string, viaPasskey bool)
// session.go
type Session struct{ User, Role, CSRF, Key, PasskeyID string } // Key = sessionKey (sha256 hex)
func begin(c, w, r, cfg, user, role, passkeyID string) *Session
func sessionLive(s model.Session, cfg *config.Config, pks *model.Passkeys, pksOK bool, now int64) bool
```
  `sessionLive` adds: `s.PasskeyID != "" && pksOK` ⇒ an entry with that id and the same role must exist. `notify.LoginNotice` gets `viaPasskey bool`; text `… hat sich per Passkey angemeldet (von <ip>).` when true.

- [ ] **Step 1: Write the failing tests** — session: a session whose `PasskeyID` names no entry → `Resume` false and the session is gone; entry with the other role → dead; `pksOK == false` → still live; `SweepSessions` removes such sessions. Login: existing `login_test.go` stays green (pure refactor); `CheckAccountPassword` wrong → `PasswordFailed` and counted, at the limit `OnLockout` once, then `PasswordBlocked`; right → `PasswordOK`, counter unchanged. Notify: passkey text.
- [ ] **Step 2–4:** run (FAIL), implement (extract the success tail of `Login` into `finishLogin` unchanged), `bash tools/check-go.sh && bash tools/test-go.sh tests/backend/session.test.mjs tests/backend/go-session.test.mjs tests/backend/dashboard-notify.test.mjs` — PASS.
- [ ] **Step 5: Commit** — `git commit -m "Anmeldung: gemeinsamer Abschluss, Sitzung an den Passkey gebunden"`

### Task 13: Passkey login on `index.php` and the login page

**Files:**
- Create: `internal/web/passkey.go`, `internal/web/passkey_test.go`
- Modify: `internal/web/pages.go`, `internal/web/templates/login.html`, `internal/web/testdata/*` (goldens), `internal/web/pages_test.go`

**Interfaces:**
- Consumes: Tasks 3, 8, 9, 11, 12; `webauthntest` for tests.
- Produces:
```go
func PasskeyOptions(c *core.Core, w http.ResponseWriter, r *http.Request)
func PasskeyLogin(c *core.Core, w http.ResponseWriter, r *http.Request, f *Form)
func passkeysOn(c *core.Core) (config.PasskeyRP, *model.Passkeys, bool) // RP usable AND store ok
type loginData struct{ Head headAssets; Error, User string; Passkey bool; PasskeyScript string }
```
  `IndexHandler`: POST `action=passkey_options|passkey_login` dispatch before `login`. Responses per design §5.5 via `JSON`. Options body: `{"ok":true,"publicKey":{"challenge":…,"rpId":…,"timeout":120000,"userVerification":"required","allowCredentials":[]}}`. Login success body `{"ok":true,"redirect":"index.php"}`. On success, after `consume`: `finishLogin(…, entry.ID)` and `c.Bg.Go("Passkey: Nutzung sichern", …)` → `UpdatePasskeys(ctx 5 s, Touch)`. On failure: journal `Passkey-Anmeldung abgelehnt pruefung=<CheckName>` (no IDs). Login page: `<meta name="passkey" content="1">` only when `passkeysOn`, a hidden `button#passkey-login.btn.btn-block.is-hidden` above the card, `<p class="login-or is-hidden">oder mit Passwort</p>`, `<p id="passkey-msg" class="msg login-passkey-msg" aria-live="polite"></p>`, script `assets/app/passkey.js?v=…` with `defer`.

- [ ] **Step 1: Write the failing tests** (`passkey_test.go`, test Core with fake clock, Go software authenticator): options shape; feature off (no `public_base_url`) → 404 `passkey_off`; `Sec-Fetch-Site: cross-site` → 403 and no throttle entry; blocked sender → 429 for options and login; success → 200 JSON, session cookie, device cookie, `OnLogin(viaPasskey=true)`, `last_used_at` set after `Bg` drains; replay of the same body → 401; failure → counted, clock advanced 1 s, 401 `passkey`, body has no check name; `limit` failures → `OnLockout` once, then a VALID assertion → 429; read-only passkey success does not clear the admin's earlier failures (refund rule). Pages: golden with and without passkey (`FW_WRITE_GOLDEN=1 go test ./internal/web -run TestPagesEqualGolden` after review of the diff).
- [ ] **Step 2–4:** run (FAIL), implement, `bash tools/check-go.sh && bash tools/test-go.sh tests/backend/session.test.mjs tests/backend/go-web.test.mjs` — PASS.
- [ ] **Step 5: Commit** — `git commit -m "Anmeldung mit Passkey: index.php und Anmeldeseite"`

### Task 14: Management actions, history and notify kind

**Files:**
- Create: `internal/dashapi/passkeys.go`, `internal/dashapi/passkeys_test.go`, `internal/notify/passkey.go`
- Modify: `internal/dashapi/actions.go`, `internal/logview/events.go` (+ golden), `internal/notify/types.go` (+ golden), `internal/web/passkey.go` (exported helpers below), `web/assets/app/logic.js` (`describeLogEntry`), `tests/dashboard/logic-log.test.mjs`

**Interfaces:**
- Consumes: Tasks 9–13.
- Produces:
  - Table rows (append after `settings_list` / with the change rows):
    `{"passkey_list", false, false, false}`, `{"passkey_register_options", true, true, false}`, `{"passkey_register", true, true, false}`, `{"passkey_delete", true, true, false}`.
  - In `web`: `func RegisterOptions(c *core.Core, s *Session, pks *model.Passkeys, rp config.PasskeyRP, handle string) Object`, `func RegisterChallengeOK(c *core.Core, s *Session) func(string) bool`, `func ConsumeChallenge(c *core.Core, token string) bool`.
  - Actions (design §5.2–5.5): `passkey_list` → `{ok, enabled, limit, passkeys:[{id, role, user, label, created_at, last_used_at, valid, current}]}` (admin: all; read-only: role `readonly` only); `passkey_register_options` (fields `label`, `password`) → label check (`code:"label"`), `CheckAccountPassword` (403 `password`, 429 `blocked`, 503 `busy`), handle via `UpdatePasskeys(EnsureHandle)` only if missing, then `{ok, publicKey}`; `passkey_register` (fields `label`, `client_data`, `attestation_object`) → `VerifyRegistration` (400 `passkey_invalid`, journal check name) → `ConsumeChallenge` → `UpdatePasskeys(Add)` with `auth_stamp = cfg.AuthStamp(role)` → `after`: `Store.Log(passkey_added)` + `notify.PasskeyNotice` → `{ok, id}`; `passkey_delete` (`id`) → scope check (404 `not_found`) → `UpdatePasskeys(Remove)` → `after`: log + notice → `{ok, ended_own_session: s.PasskeyID == id}`. Store errors map to the existing storage/emergency answers; `ErrPasskeysOff` → 409 `passkey_off`.
  - `logview`: `passkey_added`, `passkey_removed`: `Cat: catSystem, Admin: true`, fields `by`, `account`, `label`, `credential`.
  - `notify`: `KindPasskeyChanged = "passkey_changed"`, label „Passkey angelegt oder entfernt“, `DefaultEnabled: true`, default level `passive`; `func PasskeyNotice(c *core.Core, added bool, account, label, by string)`; text `Passkey '<label>' fuer <Admin|Lese-Konto> angelegt|entfernt (von <by>).` through `notify.Send` (ASCII via `bark.ASCII`).
  - `logic.js`: „Passkey „X“ für Admin angelegt (von Y)“, „Passkey „X“ des Lese-Kontos entfernt (von Y)“.

- [ ] **Step 1: Write the failing tests** — `actions_test.go` table expectations for the four rows; `passkeys_test.go` (Go authenticator through `dashapi.Handler`): wrong password → 403 and counted; register ES256 → listed, history event (admin view) with masked credential, Bark mock got the notice; read-only registers its own; read-only list shows only read-only; read-only delete of an admin id → 404, nothing removed; admin deletes the read-only passkey → its sessions die; register with a registration challenge of another session → 400; same credential twice → 409 `passkey_exists`; 21st → 409 `passkey_limit`; options `excludeCredentials` only valid ones; goldens via `FW_WRITE_GOLDEN=1`; `logic-log.test.mjs` texts.
- [ ] **Step 2–4:** run (FAIL), implement, `bash tools/check-go.sh && node --test "tests/dashboard/*.test.mjs"` — PASS.
- [ ] **Step 5: Commit** — `git commit -m "Passkeys verwalten: Liste, Anlegen, Löschen, Verlauf und Meldung"`

### Task 15: Black-box tests with a Node software authenticator

**Files:**
- Create: `tests/backend/webauthn-soft.mjs`, `tests/backend/dashboard-passkey.test.mjs`, `tests/backend/go-passkey.test.mjs`
- Modify: `tests/backend/README.md`

**Interfaces:**
- Produces (`webauthn-soft.mjs`):
```js
export function cborEncode(value) // number (int), Buffer (bytes), string (text), Array, Map; nothing else
export class SoftAuthenticator {
  constructor({ alg = 'ES256' /* or 'RS256' */, origin, rpId })
  register(publicKey, { flags, origin, type, fmt } = {}) // → { client_data, attestation_object } (base64url)
  assert(publicKey, { flags, counter, origin, type, handle } = {}) // → { id, client_data, authenticator_data, signature, user_handle }
}
export async function passkeyBackend(options) // startBackend + configure public_base_url = base with 127.0.0.1→localhost
export async function addPasskey(session, auth, label, password) // options → register → { ok, id }
export async function passkeyLogin(backend, auth, opts) // options → assert → POST; returns { status, json, cookie }
```
  Keys via `generateKeyPairSync('ec', { namedCurve: 'P-256' })` / `('rsa', { modulusLength: 2048 })`; signatures `sign('sha256', data, { key, dsaEncoding: 'der' })` resp. PKCS#1 v1.5.

- [ ] **Step 1: Write the tests** — `dashboard-passkey.test.mjs`: register needs password; ES256 and RS256 register + login; session works, `current: true`, `last_used_at` set; replay → 401; registration challenge reused for login → 401; wrong origin / UV clear / UP clear → 401; unknown credential and other account's handle → 401; counter regression → 401; password change (`backend.configure` with `OTHER_PASSWORD_HASH`) → passkey login 401, list `valid: false`, **excludeCredentials lists only valid passkeys**; delete ends the session that used it (second session → 401) and `ended_own_session` true when deleting one's own; **readonly cannot see or delete admin passkeys** (404, list unchanged); admin deletes read-only passkey; throttle: `login_max_failures` bad assertions → valid one 429 and password login 429; `Sec-Fetch-Site: cross-site` → 403, not counted; feature off → login page without `name="passkey"`, options 404; `passkey_changed` and `login_success` (enabled) reach the Bark mock with `per Passkey`; history `passkey_added` visible to admin, absent for read-only. `go-passkey.test.mjs`: passkeys survive a restart; **state.json stays schema 1 after passkey use** (`backend.files`); broken `passkeys.json` → unchanged bytes, password login ok, health `passkeys=unreadable` and still healthy; newer schema → same; Notbetrieb (`state.json` broken) → passkey login ok, register → `emergency`; old-format `sessions.json` (schema 1) keeps sessions.
- [ ] **Step 2: Run** `bash tools/test-go.sh tests/backend/dashboard-passkey.test.mjs tests/backend/go-passkey.test.mjs` — every case PASS (the server side exists since Task 14; a failing case here is a bug to fix in the owning Go task's code).
- [ ] **Step 3: Run** `bash tools/test-go.sh` (all) — PASS.
- [ ] **Step 4: Commit** — `git commit -m "Tests: Passkeys von außen mit Software-Authenticator"`

### Task 16: `passkey.js` and the login page button

**Files:**
- Create: `web/assets/app/passkey.js`, `tests/dashboard/passkey.test.mjs`
- Modify: `internal/web/pages.go` (`appScripts`: `assets/app/passkey.js` after `api.js`), `web/assets/app.css` (`.is-hidden` if missing, `.login-or`, `.login-passkey-msg`), `tests/dashboard/contrast.test.mjs` (new pairs if any), `internal/web/testdata` (app golden)

**Interfaces:**
- Produces:
```js
FW.passkey = {
  supported(),                     // !!window.PublicKeyCredential && navigator.credentials
  toB64url(buf), fromB64url(s),    // no padding, '-' '_'
  decodeRequest(publicKey), decodeCreation(publicKey), // b64url → ArrayBuffer for challenge, user.id, allow/excludeCredentials[].id
  encodeAssertion(cred), encodeAttestation(cred),      // → form fields of design §5.1/§5.2
  initLoginPage(doc),              // shows button if meta passkey=1 && supported(); prefetches options; wires click
  prepare(label, password),        // → Promise<{ok, publicKey?, code?, message?}>
  create(publicKey, label),        // MUST be called inside the click; → Promise<{ok, id?, code?, message?}>
  errorText(err)                   // NotAllowedError → 'Abgebrochen.', InvalidStateError → 'Auf diesem Gerät gibt es schon einen Passkey für dieses Konto.'
};
```
  Login page texts per design §12. Options older than 240 s are refetched on click; if `get()` then rejects with `NotAllowedError` right after a refetch, the message is „Bitte noch einmal tippen.“ (options are fresh now).

- [ ] **Step 1: Write the failing tests** (`passkey.test.mjs`, load via `helpers.mjs` like the other logic tests, fake `navigator.credentials` and `fetch`): b64url round trip for 0/1/2/3/32 bytes incl. `-`/`_`, no `=`; `decodeRequest` converts only binary fields; `supported()` false without `PublicKeyCredential`; `initLoginPage` keeps the button hidden when meta is absent; success path posts the five fields and sets `location.href = 'index.php'`; 401 text; 429 uses the blocked text; **stale options refetch and ask for a second tap**.
- [ ] **Step 2–4:** run `node --test tests/dashboard/passkey.test.mjs` (FAIL), implement, run `node --test "tests/dashboard/*.test.mjs"` and `bash tools/check-go.sh` (goldens) — PASS.
- [ ] **Step 5: Commit** — `git commit -m "Oberfläche: Passkey auf der Anmeldeseite"`

### Task 17: Settings → Konto → Passkeys

**Files:**
- Modify: `web/assets/app/store.js`, `web/assets/app/view-settings.js`, `web/assets/app/app.css`, `tests/dashboard/store.test.mjs`, `tests/dashboard/wording.test.mjs` (if it enumerates files), `tests/dashboard/contrast.test.mjs`

**Interfaces:**
- Consumes: `FW.passkey` (Task 16), actions (Task 14).
- Produces: store slice `passkeys` (`{list, enabled, limit, error}`), `rev.passkeys`; actions `store.loadPasskeys()`, `store.preparePasskey(label, password)`, `store.createPasskey(publicKey, label)`, `store.deletePasskey(id)` (confirm via `store.openConfirm`, red button, focus „Abbrechen“; own passkey adds „Du wirst dabei abgemeldet.“). Route `#/einstellungen/passkeys` allowed for both roles; `AccountGroup` gets row `set-passkeys` „Passkeys“ with the count. Page per design §12 (ids: `pk-list`, `pk-add`, `pk-sheet`, `pk-confirm-create`, `pk-del-<id>`).

- [ ] **Step 1: Write the failing tests** — `store.test.mjs`: `loadPasskeys` fills the slice; failed delete bumps `rev.passkeys`; no poller is started for passkeys; read-only route allowed. 
- [ ] **Step 2–4:** run (FAIL), implement, `node --test "tests/dashboard/*.test.mjs"` — PASS.
- [ ] **Step 5: Commit** — `git commit -m "Oberfläche: Passkeys in den Einstellungen"`

### Task 18: Chrome scenario with the virtual authenticator

**Files:**
- Modify: `tests/dashboard/e2e/cdp.mjs`, `tests/dashboard/e2e/README.md`
- Create: `tests/dashboard/e2e/scenarios/passkey.mjs`, `internal/webauthn/testdata/chrome-es256-registration.json`, `chrome-es256-assertion.json`, `chrome-rs256-registration.json`, `internal/webauthn/fixtures_test.go`

**Interfaces:**
- Produces: `Page.addVirtualAuthenticator(opts = {}) → Promise<string>` (CDP `WebAuthn.enable`, then `WebAuthn.addVirtualAuthenticator` with `protocol:'ctap2', transport:'internal', hasResidentKey:true, hasUserVerification:true, isUserVerified:true, automaticPresenceSimulation:true`), `Page.removeVirtualAuthenticator(id)`. Fixture JSON format: `{ "name", "kind": "registration"|"assertion", "rp_id", "origin", "client_data_json", "attestation_object" | ("authenticator_data", "signature", "user_handle", "credential_id", "alg", "public_key_spki", "stored_sign_count", "backup_eligible"), "expect": "ok"|"<check name>" }` (base64url). `TestRecordedFixtures` loads every `testdata/*.json` and runs `VerifyRegistration`/`VerifyAssertion` with `ChallengeOK` = equals the challenge inside the recorded client data.

- [ ] **Step 1: Write the scenario** — `passkey.mjs`: `backend.configure({ public_base_url: base.replace('127.0.0.1','localhost') })`, browse via `localhost`; cases: `no-webauthn` (script deletes `window.PublicKeyCredential` before load → button hidden, password login works); `add-and-login` (iPhone width 390×844 mobile: password login → Settings → Passkeys → add „iPhone“ → listed; log out; tap the button → app shell); `rs256` (in page: fetch options via `FW.passkey.prepare`, set `pubKeyCredParams=[{type:'public-key',alg:-257}]`, `create`, submit → listed with alg RS256, or a logged skip if Chrome chose otherwise); `eddsa-refused` (same with `-8` → server answers `passkey_invalid`, nothing listed); `delete-current` (delete the passkey of the current session → login page). Screenshots light/dark. With `FW_RECORD_FIXTURES=1` the scenario writes the posted fields of the ES256/RS256 registration and the ES256 login (plus the stored SPKI read via `backend.files`) as the fixture files above.
- [ ] **Step 2: Run** `FW_GO_BIN="$(pwd)/bin/fw-alarm" node tests/dashboard/e2e/run.mjs passkey` (after `bash tools/test-go.sh` built the binary) — PASS; then once with `FW_RECORD_FIXTURES=1` to create the fixtures.
- [ ] **Step 3: Write** `TestRecordedFixtures`; run `go test ./internal/webauthn -run Fixtures` — PASS. Mutate one byte of a recorded signature locally → FAIL with `signature` (then revert).
- [ ] **Step 4: Run** all e2e scenarios (CI loop in `.github/workflows/ci.yml` picks up the new file automatically) — PASS.
- [ ] **Step 5: Commit** — `git commit -m "Chrome-Szenario Passkey, Prüf-Daten aus dem virtuellen Authenticator"`

### Task 19: Recorder for real devices

**Files:**
- Create: `tests/backend/record-passkey.mjs`
- Modify: `tests/backend/README.md`

**Interfaces:**
- Produces: `node tests/backend/record-passkey.mjs serve --name <prefix>` — starts the bench server (`FW_GO_BIN`) with `public_base_url = http://localhost:<port>`, prints the address, logs in nothing by itself; a small HTTP proxy in front of it writes every `passkey_register` and `passkey_login` POST (fields as posted plus the server's answer and, for logins, the stored SPKI/alg/handle read from the bench `passkeys.json`) as `internal/webauthn/testdata/<prefix>-<kind>-<n>.json` in the Task 18 format. `node tests/backend/record-passkey.mjs from-passkeys <passkeys.json> --label <label> --name <prefix>` — writes a registration fixture from a stored entry's `attestation_object`/`client_data_json` (for the iPhone, from a backup).
- [ ] **Step 1: Write** the recorder, including `node tests/backend/record-passkey.mjs self-test` (drives the proxy with `SoftAuthenticator` from `webauthn-soft.mjs`: register + login as `admin`/`test`, writes `selftest-*` fixtures into a temp dir and runs `go test ./internal/webauthn -run Fixtures` against them via env `FW_WEBAUTHN_FIXTURES=<dir>`, which `TestRecordedFixtures` reads in addition to `testdata/`). Run the self-test — PASS, nothing left in `testdata/`.
- [ ] **Step 2: Commit** — `git commit -m "Mitschreiber für Passkey-Prüf-Daten echter Geräte"`

### Task 20: Documentation

**Files:**
- Modify: `CLAUDE.md` (server section: `passkeys.json`, schema per document, sessions schema 2, `internal/webauthn`, login rules, the four actions, events, notify kind, health lines, rollback note; frontend section: `passkey.js`, settings page), `server/README.md` (file table, „Zurückspielen“: check passkeys with `check-state --list`, „Rückweg“: everyone logs in once again, `passkeys.json` unreadable: what to do), `tests/backend/README.md`, `tests/dashboard/e2e/README.md`, design doc header (status „gebaut“), memory notes `go-server-migration.md`/`planned-oracle-migration.md` (passkeys built; open: user steps)
- [ ] **Step 1: Write** the changes; `node --test "tests/dashboard/*.test.mjs"` (wording test also scans Go sources) — PASS.
- [ ] **Step 2: Commit** — `git commit -m "Doku: Anmelden mit Passkey"`

---

## Spec coverage (design § → task)

§4 decision → T4–T8, T18, U4 · §5.1 → T13, T16 · §5.2 → T14, T16, T17 · §5.3/5.4/5.5 → T14, T15, T17 · §6 → T7, T8 (`TestEveryCheckIsLoadBearing`, `TestSpecStepsMapped`) · §7 → T9 · §8.1 → T10, T11 · §8.2 → T1, T2 · §8.3/8.4 → T11, T15, T20 · §9 → T3 · §10 → T12, T13 · §11 → T12, T14 · §12 → T13, T16, T17 · §13 → T7–T15 · §14 → T4–T8, T15, T18, T19.

---

## User-only steps (after Task 20)

Assign each as a task to the user (human-in-the-loop), plain words, required vs. optional.

- [ ] **U1 Deploy (required).** On the PC: `git push origin main`, `bash server/deploy.sh HEAD`, `bash server/check.sh public https://alarm.tunero.dev` → all PASS. On the VM: `sudo -u fwalarm fw-alarm health` shows `passkeys=0` and `passkey_rp=alarm.tunero.dev`. If `passkey_rp=aus`: `public_base_url` in `/etc/fw-alarm/config.toml` must be `https://alarm.tunero.dev/` (`sudo fw-alarm edit-config`).
- [ ] **U2 Register and try on real devices (required).** iPhone, Home-Screen app: Einstellungen → Konto → Passkeys → „Passkey hinzufügen“, name „iPhone“, password, „Weiter“, confirm with Face ID; log out; „Mit Passkey anmelden“. PC (Chrome or Edge): same with „PC“ and Windows Hello. Add a throw-away „Test“, delete it. Check: Verlauf shows the events, the status key got the „Passkey … angelegt“ push. Report anything odd.
- [ ] **U3 Real fixtures (optional, recommended).** Windows Hello: on the PC run `bash tools/test-go.sh` once (builds `bin/fw-alarm`), then `FW_GO_BIN="$(pwd)/bin/fw-alarm" node tests/backend/record-passkey.mjs serve --name windows-hello`, open the printed `http://localhost:…` address in Edge/Chrome, log in as `admin`/`test`, add a passkey with Windows Hello, log out, log in with it, stop with Ctrl-C. iPhone: from the newest backup `tar -xzOf ~/fw-alarm-backups/<newest>.tgz --wildcards '*passkeys.json' > "$TEMP/pk.json"`, then `node tests/backend/record-passkey.mjs from-passkeys "$TEMP/pk.json" --label iPhone --name iphone`, delete `$TEMP/pk.json`. An agent then runs `go test ./internal/webauthn -run Fixtures` and commits the fixtures (they hold only public keys, random IDs and the public address).
- [ ] **U4 Security review in a separate session (required before relying on passkeys).** Open a new session with the stronger model; it waits for your „go“. Hand it this scope:
  - parser and verifier: `internal/webauthn/` (CBOR, COSE, authData, clientData, `register.go`, `assert.go`), check every row of design §6 against WebAuthn Level 3 §7.1/§7.2 and confirm `TestEveryCheckIsLoadBearing` and `TestSpecStepsMapped` really cover them;
  - fuzzing: `go test ./internal/webauthn -fuzz=FuzzCBOR -fuzztime=10m`, likewise `FuzzCOSEKey`, `FuzzAuthData`, `FuzzVerifyAssertion`; keep any crasher as a seed;
  - differential test: in a scratch module OUTSIDE the repo (never vendored), feed the recorded fixtures and the Go software authenticator's good and broken cases to `github.com/go-webauthn/webauthn` and compare accept/reject with ours;
  - challenges (`internal/web/challenge.go`), login flow (`internal/web/passkey.go`, `login.go`: throttle order, refund rule, no slot), session binding (`session.go`), scope rules of the four actions, storage and rollback (`internal/store/passkeys.go`, sessions schema 2);
  - fix Critical/High/Medium directly on `main` (German commits, no audit document), list Low items for your decision.
- [ ] **U5 Know the way back.** If a deploy is unhealthy, `deploy.sh` puts the previous program back by itself: `state.json` is unchanged, so it starts normally; everyone (also you) logs in once again with the password (the previous program drops the new `sessions.json`), and passkeys are simply not offered until the new version is back — `passkeys.json` stays untouched. After restoring a backup: `sudo -u fwalarm fw-alarm check-state --list --config /etc/fw-alarm/config.toml` and delete passkeys you do not recognise, or change that account's password (invalidates all its passkeys).
