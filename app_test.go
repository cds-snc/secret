package app

import (
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cds-snc/secret/encryption"
	"github.com/cds-snc/secret/storage"
	"github.com/gofiber/fiber/v2"
	"github.com/google/uuid"
)

type failOnceEncryption struct {
	failed atomic.Bool
}

type failEncryptEncryption struct{}

func (e *failEncryptEncryption) Init(map[string]string) error {
	return nil
}

func (e *failEncryptEncryption) Encrypt([]byte) ([]byte, []byte, error) {
	return nil, nil, errors.New("sensitive KMS failure detail")
}

func (e *failEncryptEncryption) Decrypt(ciphertext, _ []byte) ([]byte, error) {
	return ciphertext, nil
}

type failStoreBackend struct {
	storage.NullBackend
}

func (b *failStoreBackend) Store(data, key []byte, ttl int64, clientEncrypted bool) (uuid.UUID, error) {
	return uuid.Nil, errors.New("sensitive DynamoDB failure detail")
}

func (e *failOnceEncryption) Init(map[string]string) error {
	return nil
}

func (e *failOnceEncryption) Encrypt(plaintext []byte) ([]byte, []byte, error) {
	return plaintext, nil, nil
}

func (e *failOnceEncryption) Decrypt(ciphertext, _ []byte) ([]byte, error) {
	if e.failed.CompareAndSwap(false, true) {
		return nil, fmt.Errorf("transient decryption failure")
	}
	return ciphertext, nil
}

func TestCreateApp(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		want string
	}{
		{
			name: "Create App",
			want: "App",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})
			if got == nil {
				t.Errorf("CreateApp() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCreateAppGetHome(t *testing.T) {
	t.Parallel()

	app := CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})

	req := httptest.NewRequest("GET", "/", nil)
	resp, _ := app.Test(req)

	if resp.StatusCode != fiber.StatusOK {
		t.Errorf("CreateApp() GET / = %v, want %v", resp.StatusCode, fiber.StatusOK)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store, max-age=0" {
		t.Errorf("Cache-Control = %q, want %q", got, "no-store, max-age=0")
	}

	body, _ := io.ReadAll(resp.Body)

	// Check if the body contains the correct string
	if !strings.Contains(string(body), "generate-div") {
		t.Errorf("CreateApp() GET / = %v, want %v", string(body), "generate-div")
	}
}

func TestCreateAppGetIndexHtml(t *testing.T) {
	t.Parallel()

	// CloudFront's default_root_object rewrites "/" to "/index.html"
	app := CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})

	req := httptest.NewRequest("GET", "/index.html", nil)
	resp, _ := app.Test(req)

	if resp.StatusCode != fiber.StatusOK {
		t.Errorf("CreateApp() GET /index.html = %v, want %v", resp.StatusCode, fiber.StatusOK)
	}

	body, _ := io.ReadAll(resp.Body)

	if !strings.Contains(string(body), "generate-div") {
		t.Errorf("CreateApp() GET /index.html = %v, want %v", string(body), "generate-div")
	}
}

func TestCreateAppRendersVersionedClientEncryption(t *testing.T) {
	t.Parallel()

	app := CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})
	req := httptest.NewRequest("GET", "/", nil)
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("CreateApp() GET / returned an error: %v", err)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading GET / response: %v", err)
	}

	page := string(body)
	for _, expected := range []string{
		`const ENVELOPE_PREFIX = "emc:v2:"`,
		`const PBKDF2_ITERATIONS = 600000`,
		`name: "AES-GCM"`,
		`client_encrypted: clientEncrypted`,
	} {
		if !strings.Contains(page, expected) {
			t.Errorf("CreateApp() GET / did not render %q", expected)
		}
	}
	for _, removed := range []string{"CryptoJS", "decryptLegacy", "looksLikeLegacyEnvelope"} {
		if strings.Contains(page, removed) {
			t.Errorf("CreateApp() GET / still rendered removed legacy code %q", removed)
		}
	}
}

func TestCreateAppRendersLocalizedDecryptionError(t *testing.T) {
	t.Parallel()

	app := CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})
	req := httptest.NewRequest("GET", "/fr/view/00000000-0000-0000-0000-000000000000", nil)
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("CreateApp() GET French view returned an error: %v", err)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading French view response: %v", err)
	}

	page := string(body)
	if !strings.Contains(page, "Le mot de passe est incorrect ou le message chiffré est endommagé.") {
		t.Error("CreateApp() did not render the localized decryption error")
	}
	if !strings.Contains(page, "Ce message a été chiffré avec un mot de passe additionnel.") {
		t.Error("CreateApp() did not render the localized encrypted-message notice")
	}
}

func TestCreateAppGetHomeWithOptionalAdditionalPassword(t *testing.T) {
	t.Parallel()

	app := CreateAppWithConfig(&encryption.NullEncryption{}, &storage.NullBackend{}, AppConfig{})

	req := httptest.NewRequest("GET", "/", nil)
	resp, _ := app.Test(req)

	if resp.StatusCode != fiber.StatusOK {
		t.Errorf("CreateApp() GET / = %v, want %v", resp.StatusCode, fiber.StatusOK)
	}

	body, _ := io.ReadAll(resp.Body)
	bodyString := string(body)

	if !strings.Contains(bodyString, `label="Optional password"`) {
		t.Errorf("CreateApp() GET / = %v, want %v", bodyString, `label="Optional password"`)
	}

	if !strings.Contains(bodyString, `const requireAdditionalPassword = false;`) {
		t.Errorf("CreateApp() GET / = %v, want %v", bodyString, `const requireAdditionalPassword = false;`)
	}

	if strings.Contains(bodyString, `error-message="Enter an additional password"`) {
		t.Errorf("CreateApp() GET / should not require an additional password by default")
	}
}

func TestCreateAppGetHomeWithRequiredAdditionalPassword(t *testing.T) {
	t.Parallel()

	app := CreateAppWithConfig(
		&encryption.NullEncryption{},
		&storage.NullBackend{},
		AppConfig{RequireAdditionalPassword: true},
	)

	req := httptest.NewRequest("GET", "/", nil)
	resp, _ := app.Test(req)

	if resp.StatusCode != fiber.StatusOK {
		t.Errorf("CreateApp() GET / = %v, want %v", resp.StatusCode, fiber.StatusOK)
	}

	body, _ := io.ReadAll(resp.Body)
	bodyString := string(body)

	if !strings.Contains(bodyString, `label="Additional password"`) {
		t.Errorf("CreateApp() GET / = %v, want %v", bodyString, `label="Additional password"`)
	}

	if !strings.Contains(bodyString, `error-message="Enter an additional password"`) {
		t.Errorf("CreateApp() GET / = %v, want %v", bodyString, `error-message="Enter an additional password"`)
	}

	if !strings.Contains(bodyString, `const requireAdditionalPassword = true;`) {
		t.Errorf("CreateApp() GET / = %v, want %v", bodyString, `const requireAdditionalPassword = true;`)
	}
}

func TestCreateAppGetHomeWithRequiredAdditionalPasswordInFrench(t *testing.T) {
	t.Parallel()

	app := CreateAppWithConfig(
		&encryption.NullEncryption{},
		&storage.NullBackend{},
		AppConfig{RequireAdditionalPassword: true},
	)

	req := httptest.NewRequest("GET", "/fr", nil)
	resp, _ := app.Test(req)

	if resp.StatusCode != fiber.StatusOK {
		t.Errorf("CreateApp() GET /fr = %v, want %v", resp.StatusCode, fiber.StatusOK)
	}

	body, _ := io.ReadAll(resp.Body)
	bodyString := string(body)

	if !strings.Contains(bodyString, `label="Mot de passe additionnel"`) {
		t.Errorf("CreateApp() GET /fr = %v, want %v", bodyString, `label="Mot de passe additionnel"`)
	}

	if !strings.Contains(bodyString, `error-message="Entrez un mot de passe additionnel"`) {
		t.Errorf("CreateApp() GET /fr = %v, want %v", bodyString, `error-message="Entrez un mot de passe additionnel"`)
	}

	if !strings.Contains(bodyString, `const requireAdditionalPassword = true;`) {
		t.Errorf("CreateApp() GET /fr = %v, want %v", bodyString, `const requireAdditionalPassword = true;`)
	}
}

func TestCreateAppGetVersionWithGitShaSetAndWithout(t *testing.T) {
	t.Parallel()

	os.Setenv("GIT_SHA", "test")

	app := CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})

	req := httptest.NewRequest("GET", "/version", nil)
	resp, _ := app.Test(req)

	if resp.StatusCode != fiber.StatusOK {
		t.Errorf("CreateApp() GET /version = %v, want %v", resp.StatusCode, fiber.StatusOK)
	}

	body, _ := io.ReadAll(resp.Body)

	want := fmt.Sprintf(`{"version":"%s"}`, "test")

	//Check if the body contains the right JSON response
	if string(body) != want {
		t.Errorf("CreateApp() GET /version = %v, want %v", string(body), want)
	}

	os.Unsetenv("GIT_SHA")

	app = CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})

	req = httptest.NewRequest("GET", "/version", nil)
	resp, _ = app.Test(req)

	if resp.StatusCode != fiber.StatusOK {
		t.Errorf("CreateApp() GET /version = %v, want %v", resp.StatusCode, fiber.StatusOK)
	}

	body, _ = io.ReadAll(resp.Body)

	want = fmt.Sprintf(`{"version":"%s"}`, "dev")

	//Check if the body contains the right JSON response
	if string(body) != want {
		t.Errorf("CreateApp() GET /version = %v, want %v", string(body), want)
	}
}

func TestCreateAppGetHomeWithLanguage(t *testing.T) {
	t.Parallel()

	app := CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})

	req := httptest.NewRequest("GET", "/fr", nil)
	resp, _ := app.Test(req)

	if resp.StatusCode != fiber.StatusOK {
		t.Errorf("CreateApp() GET /fr = %v, want %v", resp.StatusCode, fiber.StatusOK)
	}

	body, _ := io.ReadAll(resp.Body)

	// Check if the body contains the correct string
	if !strings.Contains(string(body), "generate-div") {
		t.Errorf("CreateApp() GET /fr = %v, want %v", string(body), "generate-div")
	}

	// Check if the body contains the correct string for a language switch
	if !strings.Contains(string(body), `lang-href="/en"`) {
		t.Errorf("CreateApp() GET /fr = %v, want %v", string(body), `lang-href="/en"`)
	}
}

func TestCreateAppGetViewWithIvalidUUID(t *testing.T) {
	t.Parallel()

	app := CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})

	req := httptest.NewRequest("GET", "/en/view/invalid-uuid", nil)
	resp, _ := app.Test(req)

	if resp.StatusCode != fiber.StatusBadRequest {
		t.Errorf("CreateApp() GET /en/view/invalid-uuid = %v, want %v", resp.StatusCode, fiber.StatusBadRequest)
	}
}

func TestCreateAppGetViewWithInvalidUUIDRendersTranslatedPage(t *testing.T) {
	t.Parallel()

	app := CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})

	tests := []struct {
		path      string
		lang      string
		want      string
		notWanted string
	}{
		{"/fr/view/abc", "fr", "Le lien est incomplet ou endommagé", "Invalid UUID"},
		{"/en/view/abc", "en", "This secret link is not valid", "Invalid UUID"},
		// An unsupported language falls back to English rather than rendering untranslated text.
		{"/de/view/abc", "en", "This secret link is not valid", "Invalid UUID"},
	}

	for _, tc := range tests {
		resp, err := app.Test(httptest.NewRequest("GET", tc.path, nil))
		if err != nil {
			t.Fatalf("GET %s returned an error: %v", tc.path, err)
		}
		if resp.StatusCode != fiber.StatusBadRequest {
			t.Errorf("GET %s = %v, want %v", tc.path, resp.StatusCode, fiber.StatusBadRequest)
		}
		body, _ := io.ReadAll(resp.Body)
		page := string(body)
		if !strings.Contains(page, `<html lang="`+tc.lang+`"`) {
			t.Errorf("GET %s did not render lang=%q", tc.path, tc.lang)
		}
		if !strings.Contains(page, tc.want) {
			t.Errorf("GET %s did not contain %q", tc.path, tc.want)
		}
		if strings.Contains(page, tc.notWanted) {
			t.Errorf("GET %s contained untranslated %q", tc.path, tc.notWanted)
		}
	}
}

func TestCreateAppHeadingFollowsLanguage(t *testing.T) {
	t.Parallel()

	app := CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})

	for path, want := range map[string]string{
		"/":   "<h1 class=\"mb-500 mt-400\">Encrypted Message</h1>",
		"/en": "<h1 class=\"mb-500 mt-400\">Encrypted Message</h1>",
		"/fr": "<h1 class=\"mb-500 mt-400\">Message chiffré</h1>",
	} {
		resp, err := app.Test(httptest.NewRequest("GET", path, nil))
		if err != nil {
			t.Fatalf("GET %s returned an error: %v", path, err)
		}
		body, _ := io.ReadAll(resp.Body)
		page := string(body)
		if !strings.Contains(page, want) {
			t.Errorf("GET %s did not contain heading %q", path, want)
		}
		if strings.Contains(page, "Crypté") {
			t.Errorf("GET %s still contains the bilingual heading", path)
		}
	}
}

func TestCreateAppTranslatesFormForEachLanguage(t *testing.T) {
	t.Parallel()

	app := CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})

	tests := []struct {
		path      string
		want      string
		notWanted string
	}{
		{"/en", "Create a secret link", "Créer un lien secret"},
		{"/fr", "Créer un lien secret", "Create a secret link"},
	}

	for _, tc := range tests {
		resp, err := app.Test(httptest.NewRequest("GET", tc.path, nil))
		if err != nil {
			t.Fatalf("GET %s returned an error: %v", tc.path, err)
		}
		if resp.StatusCode != fiber.StatusOK {
			t.Errorf("GET %s = %v, want %v", tc.path, resp.StatusCode, fiber.StatusOK)
		}
		body, _ := io.ReadAll(resp.Body)
		page := string(body)
		if !strings.Contains(page, tc.want) {
			t.Errorf("GET %s did not contain localized text %q", tc.path, tc.want)
		}
		if strings.Contains(page, tc.notWanted) {
			t.Errorf("GET %s contained text from the other locale %q", tc.path, tc.notWanted)
		}
	}
}

func TestCreateAppAPIErrorsFollowAcceptLanguage(t *testing.T) {
	t.Parallel()

	app := CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})

	tests := []struct {
		acceptLanguage string
		want           string
	}{
		{"", "Invalid UUID"},
		{"en-CA,en;q=0.9", "Invalid UUID"},
		{"fr-CA,fr;q=0.9", "UUID non valide"},
		{"de", "Invalid UUID"},
	}

	for _, tc := range tests {
		req := httptest.NewRequest("DELETE", "/delete/invalid-uuid", nil)
		if tc.acceptLanguage != "" {
			req.Header.Set("Accept-Language", tc.acceptLanguage)
		}
		resp, err := app.Test(req)
		if err != nil {
			t.Fatalf("DELETE with Accept-Language %q returned an error: %v", tc.acceptLanguage, err)
		}
		if resp.StatusCode != fiber.StatusBadRequest {
			t.Errorf("Accept-Language %q status = %v, want %v", tc.acceptLanguage, resp.StatusCode, fiber.StatusBadRequest)
		}
		body, _ := io.ReadAll(resp.Body)
		if string(body) != tc.want {
			t.Errorf("Accept-Language %q body = %q, want %q", tc.acceptLanguage, body, tc.want)
		}
	}
}

func TestCreateAppGetViewWithValidUUID(t *testing.T) {
	t.Parallel()

	app := CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})

	req := httptest.NewRequest("GET", "/en/view/00000000-0000-0000-0000-000000000000", nil)
	resp, _ := app.Test(req)

	if resp.StatusCode != fiber.StatusOK {
		t.Errorf("CreateApp() GET /en/view/00000000-0000-0000-0000-000000000000 = %v, want %v", resp.StatusCode, fiber.StatusOK)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store, max-age=0" {
		t.Errorf("Cache-Control = %q, want %q", got, "no-store, max-age=0")
	}

	body, _ := io.ReadAll(resp.Body)

	// Check if the body contains the correct string
	if !strings.Contains(string(body), "confirm-div") {
		t.Errorf("CreateApp() GET /en/view/00000000-0000-0000-0000-000000000000 = %v, want %v", string(body), "confirm-div")
	}
	if !strings.Contains(string(body), `class="d-none" id="decrypt-div"`) {
		t.Error("CreateApp() view page did not hide password controls by default")
	}
}

func TestCreateAppPostDecryptWithInvalidUUID(t *testing.T) {
	t.Parallel()

	app := CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})

	req := httptest.NewRequest("POST", "/decrypt/invalid-uuid", nil)
	resp, _ := app.Test(req)

	if resp.StatusCode != fiber.StatusBadRequest {
		t.Errorf("CreateApp() POST /decrypt/invalid-uuid = %v, want %v", resp.StatusCode, fiber.StatusBadRequest)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store, max-age=0" {
		t.Errorf("Cache-Control = %q, want %q", got, "no-store, max-age=0")
	}
}

func TestCreateAppPostDecryptMissingSecretReturnsNotFoundWithoutDecryption(t *testing.T) {
	t.Parallel()

	encryptionBackend := &failOnceEncryption{}
	app := CreateApp(encryptionBackend, &storage.NullBackend{})
	req := httptest.NewRequest("POST", "/decrypt/"+uuid.NewString(), nil)
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("POST /decrypt failed: %v", err)
	}

	if resp.StatusCode != fiber.StatusNotFound {
		t.Fatalf("POST /decrypt status = %d, want %d", resp.StatusCode, fiber.StatusNotFound)
	}
	if encryptionBackend.failed.Load() {
		t.Fatal("decryption backend was called for a missing secret")
	}
}

func TestCreateAppPostDecryptWithValidUUID(t *testing.T) {
	t.Parallel()

	backend := &storage.InMemoryStorageBackend{}
	backend.Init(map[string]string{})

	id, _ := backend.Store([]byte("test"), []byte("test"), time.Now().Add(time.Hour).Unix(), false)

	app := CreateApp(&encryption.NullEncryption{}, backend)

	req := httptest.NewRequest("POST", "/decrypt/"+id.String(), nil)
	resp, _ := app.Test(req)

	if resp.StatusCode != fiber.StatusOK {
		t.Errorf("CreateApp() POST /decrypt/valid-uuid = %v, want %v", resp.StatusCode, fiber.StatusOK)
	}
	if got := resp.Header.Get("Cache-Control"); got != "no-store, max-age=0" {
		t.Errorf("Cache-Control = %q, want %q", got, "no-store, max-age=0")
	}

	body, _ := io.ReadAll(resp.Body)

	//Check if the body contains the right JSON response
	if !strings.Contains(string(body), `"body":"test"`) ||
		!strings.Contains(string(body), `"client_encrypted":false`) {
		t.Errorf("CreateApp() POST /decrypt/valid-uuid returned unexpected body: %s", body)
	}

	// Check if the data was deleted from the storage backend
	_, err := backend.Claim(id, time.Minute)
	if !errors.Is(err, storage.ErrSecretNotFound) {
		t.Errorf("Claim() after decrypt = %v, want ErrSecretNotFound", err)
	}
}

func TestCreateAppGetDoesNotRetrieveSecret(t *testing.T) {
	t.Parallel()

	backend := &storage.InMemoryStorageBackend{}
	if err := backend.Init(map[string]string{}); err != nil {
		t.Fatalf("Init() failed: %v", err)
	}
	id, err := backend.Store([]byte("test"), nil, time.Now().Add(time.Hour).Unix(), false)
	if err != nil {
		t.Fatalf("Store() failed: %v", err)
	}

	app := CreateApp(&encryption.NullEncryption{}, backend)
	resp, err := app.Test(httptest.NewRequest("GET", "/decrypt/"+id.String(), nil))
	if err != nil {
		t.Fatalf("GET /decrypt returned an error: %v", err)
	}
	if resp.StatusCode == fiber.StatusOK {
		t.Fatal("GET /decrypt unexpectedly retrieved the secret")
	}

	claim, err := backend.Claim(id, time.Minute)
	if err != nil {
		t.Fatalf("secret was consumed by GET /decrypt: %v", err)
	}
	if err := backend.Release(id, claim.Token); err != nil {
		t.Fatalf("Release() failed: %v", err)
	}
}

func TestCreateAppConcurrentDecryptHasExactlyOneWinner(t *testing.T) {
	t.Parallel()

	backend := &storage.InMemoryStorageBackend{}
	if err := backend.Init(map[string]string{}); err != nil {
		t.Fatalf("Init() failed: %v", err)
	}
	id, err := backend.Store([]byte("test"), nil, time.Now().Add(time.Hour).Unix(), false)
	if err != nil {
		t.Fatalf("Store() failed: %v", err)
	}

	app := CreateApp(&encryption.NullEncryption{}, backend)
	const contenders = 32
	start := make(chan struct{})
	statuses := make(chan int, contenders)
	var wg sync.WaitGroup

	for range contenders {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start

			req := httptest.NewRequest("POST", "/decrypt/"+id.String(), nil)
			resp, requestErr := app.Test(req)
			if requestErr != nil {
				t.Errorf("POST /decrypt returned an error: %v", requestErr)
				return
			}
			statuses <- resp.StatusCode
		}()
	}

	close(start)
	wg.Wait()
	close(statuses)

	successes := 0
	for status := range statuses {
		if status == fiber.StatusOK {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("successful concurrent decryptions = %d, want exactly 1", successes)
	}
}

func TestCreateAppReleasesClaimAfterDecryptionFailure(t *testing.T) {
	t.Parallel()

	backend := &storage.InMemoryStorageBackend{}
	if err := backend.Init(map[string]string{}); err != nil {
		t.Fatalf("Init() failed: %v", err)
	}
	id, err := backend.Store([]byte("test"), nil, time.Now().Add(time.Hour).Unix(), false)
	if err != nil {
		t.Fatalf("Store() failed: %v", err)
	}

	app := CreateApp(&failOnceEncryption{}, backend)
	first, _ := app.Test(httptest.NewRequest("POST", "/decrypt/"+id.String(), nil))
	if first.StatusCode != fiber.StatusInternalServerError {
		t.Fatalf("first decrypt status = %d, want %d", first.StatusCode, fiber.StatusInternalServerError)
	}
	firstBody, _ := io.ReadAll(first.Body)
	if string(firstBody) != "Internal server error" {
		t.Fatalf("first decrypt body = %q, want generic internal error", firstBody)
	}

	second, _ := app.Test(httptest.NewRequest("POST", "/decrypt/"+id.String(), nil))
	if second.StatusCode != fiber.StatusOK {
		t.Fatalf("retry decrypt status = %d, want %d", second.StatusCode, fiber.StatusOK)
	}

	third, _ := app.Test(httptest.NewRequest("POST", "/decrypt/"+id.String(), nil))
	if third.StatusCode != fiber.StatusNotFound {
		t.Fatalf("decrypt after successful retry status = %d, want %d", third.StatusCode, fiber.StatusNotFound)
	}
}

func TestCreateAppDeleteInvalidUUID(t *testing.T) {
	t.Parallel()

	app := CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})

	req := httptest.NewRequest("DELETE", "/delete/invalid-uuid", nil)
	resp, _ := app.Test(req)

	if resp.StatusCode != fiber.StatusBadRequest {
		t.Errorf("CreateApp() DELETE /delete/invalid-uuid = %v, want %v", resp.StatusCode, fiber.StatusBadRequest)
	}
}

func TestCreateAppDeleteValidUUID(t *testing.T) {
	t.Parallel()

	backend := &storage.InMemoryStorageBackend{}
	backend.Init(map[string]string{})

	id, _ := backend.Store([]byte("test"), []byte("test"), time.Now().Add(time.Hour).Unix(), false)

	app := CreateApp(&encryption.NullEncryption{}, backend)

	req := httptest.NewRequest("DELETE", "/delete/"+id.String(), nil)
	resp, _ := app.Test(req)

	if resp.StatusCode != fiber.StatusOK {
		t.Errorf("CreateApp() DELETE /delete/valid-uuid = %v, want %v", resp.StatusCode, fiber.StatusOK)
	}

	body, _ := io.ReadAll(resp.Body)

	//Check if the body contains the right JSON response
	if !strings.Contains(string(body), `{"status":"OK"}`) {
		t.Errorf("CreateApp() DELETE /delete/valid-uuid = %v, want %v", string(body), `{"status":"OK"}`)
	}

	// Check if the data was deleted from the storage backend
	_, err := backend.Claim(id, time.Minute)
	if !errors.Is(err, storage.ErrSecretNotFound) {
		t.Errorf("Claim() after delete = %v, want ErrSecretNotFound", err)
	}
}

func TestCreateAppPostEncrypt(t *testing.T) {
	t.Parallel()

	app := CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})

	ttl := fmt.Sprint(time.Now().Add(time.Hour).Unix())

	req := httptest.NewRequest("POST", "/encrypt", strings.NewReader(`{"body":"test", "ttl":`+ttl+`}`))
	req.Header.Set("Content-Type", "application/json")
	resp, _ := app.Test(req)

	if resp.StatusCode != fiber.StatusOK {
		t.Errorf("CreateApp() POST /encrypt = %v, want %v", resp.StatusCode, fiber.StatusOK)
	}

	body, _ := io.ReadAll(resp.Body)

	//Check if the body contains a UUID id
	if !strings.Contains(string(body), `"id":"`) {
		t.Errorf("CreateApp() POST /encrypt = %v, want %v", string(body), `"id":"`)
	}
}

func TestCreateAppPostEncryptDoesNotExposeBackendErrors(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		encryption encryption.EncryptionBackend
		storage    storage.StorageBackend
	}{
		{
			name:       "KMS failure",
			encryption: &failEncryptEncryption{},
			storage:    &storage.NullBackend{},
		},
		{
			name:       "DynamoDB failure",
			encryption: &encryption.NullEncryption{},
			storage:    &failStoreBackend{},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ttl := fmt.Sprint(time.Now().Add(time.Hour).Unix())
			app := CreateApp(tt.encryption, tt.storage)
			req := httptest.NewRequest("POST", "/encrypt", strings.NewReader(`{"body":"test","ttl":`+ttl+`}`))
			req.Header.Set("Content-Type", "application/json")
			resp, err := app.Test(req)
			if err != nil {
				t.Fatalf("POST /encrypt failed: %v", err)
			}
			body, _ := io.ReadAll(resp.Body)
			if resp.StatusCode != fiber.StatusInternalServerError {
				t.Fatalf("POST /encrypt status = %d, want %d", resp.StatusCode, fiber.StatusInternalServerError)
			}
			if string(body) != "Internal server error" {
				t.Fatalf("POST /encrypt body = %q, want generic internal error", body)
			}
		})
	}
}

func TestCreateAppDecryptUsesStoredClientEncryptionMarker(t *testing.T) {
	t.Parallel()

	const envelope = `emc:v2:{"v":2,"k":"PBKDF2-SHA-256","i":600000,"s":"AAAAAAAAAAAAAAAAAAAAAA","c":"AES-256-GCM","n":"AAAAAAAAAAAAAAAA","d":"AAAAAAAAAAAAAAAAAAAAAA"}`

	tests := []struct {
		name            string
		body            string
		clientEncrypted bool
	}{
		{
			name:            "encrypted envelope",
			body:            envelope,
			clientEncrypted: true,
		},
		{
			name:            "plaintext that resembles an envelope",
			body:            envelope,
			clientEncrypted: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			backend := &storage.InMemoryStorageBackend{}
			if err := backend.Init(map[string]string{}); err != nil {
				t.Fatalf("Init() failed: %v", err)
			}
			id, err := backend.Store([]byte(tt.body), nil, time.Now().Add(time.Hour).Unix(), tt.clientEncrypted)
			if err != nil {
				t.Fatalf("Store() failed: %v", err)
			}

			app := CreateApp(&encryption.NullEncryption{}, backend)
			resp, err := app.Test(httptest.NewRequest("POST", "/decrypt/"+id.String(), nil))
			if err != nil {
				t.Fatalf("POST /decrypt failed: %v", err)
			}
			body, err := io.ReadAll(resp.Body)
			if err != nil {
				t.Fatalf("reading response: %v", err)
			}
			want := fmt.Sprintf(`"client_encrypted":%t`, tt.clientEncrypted)
			if !strings.Contains(string(body), want) {
				t.Fatalf("POST /decrypt response = %s, want %s", body, want)
			}
		})
	}
}

func TestClientEncryptionEnvelopeDetection(t *testing.T) {
	t.Parallel()

	const valid = `emc:v2:{"v":2,"k":"PBKDF2-SHA-256","i":600000,"s":"AAAAAAAAAAAAAAAAAAAAAA","c":"AES-256-GCM","n":"AAAAAAAAAAAAAAAA","d":"AAAAAAAAAAAAAAAAAAAAAA"}`
	tests := []struct {
		name string
		body string
		want bool
	}{
		{name: "valid current envelope", body: valid, want: true},
		{name: "prefix only", body: CLIENT_ENCRYPTION_PREFIX, want: false},
		{name: "wrong iterations", body: strings.Replace(valid, "600000", "128", 1), want: false},
		{name: "unknown field", body: strings.Replace(valid, `"v":2`, `"v":2,"extra":true`, 1), want: false},
		{name: "legacy CryptoJS payload", body: strings.Repeat("a", 64) + "Zm9v", want: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isClientEncryptionEnvelope(tt.body); got != tt.want {
				t.Fatalf("isClientEncryptionEnvelope() = %t, want %t", got, tt.want)
			}
		})
	}
}

func TestCreateAppRejectsInvalidMarkedClientEnvelope(t *testing.T) {
	t.Parallel()

	app := CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})
	ttl := fmt.Sprint(time.Now().Add(time.Hour).Unix())
	req := httptest.NewRequest(
		"POST",
		"/encrypt",
		strings.NewReader(`{"body":"not-an-envelope","client_encrypted":true,"ttl":`+ttl+`}`),
	)
	req.Header.Set("Content-Type", "application/json")
	resp, _ := app.Test(req)

	if resp.StatusCode != fiber.StatusBadRequest {
		t.Fatalf("POST /encrypt status = %d, want %d", resp.StatusCode, fiber.StatusBadRequest)
	}
}

func TestCreateAppPostEncryptWithRequiredAdditionalPasswordFlag(t *testing.T) {
	t.Parallel()

	app := CreateAppWithConfig(
		&encryption.NullEncryption{},
		&storage.NullBackend{},
		AppConfig{RequireAdditionalPassword: true},
	)

	ttl := fmt.Sprint(time.Now().Add(time.Hour).Unix())

	req := httptest.NewRequest("POST", "/encrypt", strings.NewReader(`{"body":"test", "ttl":`+ttl+`}`))
	req.Header.Set("Content-Type", "application/json")
	resp, _ := app.Test(req)

	if resp.StatusCode != fiber.StatusOK {
		t.Errorf("CreateApp() POST /encrypt = %v, want %v", resp.StatusCode, fiber.StatusOK)
	}
}

func TestCreateAppPostEncryptWithInvalidJSON(t *testing.T) {
	t.Parallel()

	app := CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})

	req := httptest.NewRequest("POST", "/encrypt", strings.NewReader(`{"body":"test", "ttl":`))
	req.Header.Set("Content-Type", "application/json")
	resp, _ := app.Test(req)

	if resp.StatusCode != fiber.StatusBadRequest {
		t.Errorf("CreateApp() POST /encrypt = %v, want %v", resp.StatusCode, fiber.StatusBadRequest)
	}
}

func TestCreateAppPostEncryptWithInvalidBody(t *testing.T) {
	t.Parallel()

	app := CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})

	req := httptest.NewRequest("POST", "/encrypt", strings.NewReader(`{"body":"`+strings.Repeat("a", MAX_SECRET_LENGTH+1)+`", "ttl":1000}`))
	req.Header.Set("Content-Type", "application/json")
	resp, _ := app.Test(req)

	if resp.StatusCode != fiber.StatusBadRequest {
		t.Errorf("CreateApp() POST /encrypt = %v, want %v", resp.StatusCode, fiber.StatusBadRequest)
	}
}

func TestCreateAppPostEncryptWithInvalidTTL(t *testing.T) {
	t.Parallel()

	app := CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})

	req := httptest.NewRequest("POST", "/encrypt", strings.NewReader(`{"body":"test", "ttl":0}`))
	req.Header.Set("Content-Type", "application/json")
	resp, _ := app.Test(req)

	if resp.StatusCode != fiber.StatusBadRequest {
		t.Errorf("CreateApp() POST /encrypt = %v, want %v", resp.StatusCode, fiber.StatusBadRequest)
	}
	body, _ := io.ReadAll(resp.Body)
	if string(body) != "invalid TTL" {
		t.Errorf("POST /encrypt body = %q, want useful validation error", body)
	}
}

func TestGetOtherLanguage(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		language string
		want     string
	}{
		{
			name:     "English",
			language: "en",
			want:     "fr",
		},
		{
			name:     "French",
			language: "fr",
			want:     "en",
		},
		{
			name:     "Spanish",
			language: "es",
			want:     "en",
		},
		{
			name:     "German",
			language: "de",
			want:     "en",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := getOtherLanguage(tt.language)
			if got != tt.want {
				t.Errorf("getOtherLanguage() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestLoadLocales(t *testing.T) {
	t.Parallel()

	locales := loadLocales()
	if len(locales) != 2 {
		t.Fatalf("loadLocales() returned %d locales, want 2", len(locales))
	}

	for language, translations := range locales {
		otherLanguage := getOtherLanguage(language)
		otherTranslations, ok := locales[otherLanguage]
		if !ok {
			t.Fatalf("locale %q has no corresponding %q locale", language, otherLanguage)
		}

		for key, value := range translations {
			if value == "" {
				t.Errorf("locale %q has an empty translation for %q", language, key)
			}
			if _, ok := otherTranslations[key]; !ok {
				t.Errorf("locale %q has no matching key %q", otherLanguage, key)
			}
		}

		for key := range otherTranslations {
			if _, ok := translations[key]; !ok {
				t.Errorf("locale %q has no matching key %q", language, key)
			}
		}
	}
}

func TestFrenchLocaleTranslations(t *testing.T) {
	t.Parallel()

	translations := loadLocales()["fr"]
	want := map[string]string{
		"Paste a password, secret message or private link below.": "Collez votre mot de passe, message secret ou lien privé ci-dessous.",
		"Keep sensitive info out of your email and chat logs.":    "Ne stockez aucune information confidentielle dans vos courriels ou fils de discussion.",
		"Share this link:":                    "Partager ce lien :",
		"Burn this secret":                    "Supprimer ce secret",
		"Click \"View Secret\" to continue":   "Cliquez sur « Consulter le secret » pour continuer",
		"Careful: We will only show it once.": "Attention : le secret ne sera affiché qu’une seule fois.",
		"This message is for you:":            "Ce message est pour vous :",
		"Decrypt message with password":       "Déchiffrer le message avec un mot de passe",
	}

	for key, expected := range want {
		t.Run(key, func(t *testing.T) {
			if got := translations[key]; got != expected {
				t.Errorf("French translation for %q = %q, want %q", key, got, expected)
			}
		})
	}

	app := CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})
	pages := map[string][]string{
		"/fr": {
			"Collez votre mot de passe, message secret ou lien privé ci-dessous.",
			"Ne stockez aucune information confidentielle dans vos courriels ou fils de discussion.",
			"Partager ce lien :",
			"Supprimer ce secret",
		},
		"/fr/view/0b6f2a48-5c8e-4d7e-9a53-7c1f1d1d2f10": {
			"Cliquez sur « Consulter le secret » pour continuer",
			"Attention : le secret ne sera affiché qu’une seule fois.",
			"Ce message est pour vous :",
			"Déchiffrer le message avec un mot de passe",
		},
	}
	for path, expectedTexts := range pages {
		resp, err := app.Test(httptest.NewRequest("GET", path, nil))
		if err != nil {
			t.Fatalf("GET %s returned an error: %v", path, err)
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("reading GET %s response: %v", path, err)
		}
		for _, expected := range expectedTexts {
			if !strings.Contains(string(body), expected) {
				t.Errorf("GET %s did not contain French text %q", path, expected)
			}
		}
	}
}

func TestFrenchSecretContentPlaceholderUsesEllipsis(t *testing.T) {
	t.Parallel()

	const expectedPlaceholder = "Votre contenu secret est à coller ici..."
	if got := loadLocales()["fr"]["Secret content goes here..."]; got != expectedPlaceholder {
		t.Fatalf("French secret-content placeholder = %q, want %q", got, expectedPlaceholder)
	}

	app := CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})
	resp, err := app.Test(httptest.NewRequest("GET", "/fr", nil))
	if err != nil {
		t.Fatalf("GET /fr returned an error: %v", err)
	}
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("reading GET /fr response: %v", err)
	}
	if !strings.Contains(string(body), `placeholder="`+expectedPlaceholder+`"`) {
		t.Errorf("GET /fr did not render the French placeholder %q", expectedPlaceholder)
	}
}

func TestCreateAppLanguageSwitchKeepsThePage(t *testing.T) {
	t.Parallel()

	app := CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})
	id := "0b6f2a48-5c8e-4d7e-9a53-7c1f1d1d2f10"

	tests := []struct {
		path   string
		status int
		want   string
	}{
		{"/", fiber.StatusOK, `lang-href="/fr"`},
		{"/?campaign=secret-link&source=home", fiber.StatusOK, `lang-href="/fr?campaign=secret-link&amp;source=home"`},
		{"/index.html?campaign=secret-link", fiber.StatusOK, `lang-href="/fr?campaign=secret-link"`},
		{"/en", fiber.StatusOK, `lang-href="/fr"`},
		{"/fr", fiber.StatusOK, `lang-href="/en"`},
		{"/en/view/" + id, fiber.StatusOK, `lang-href="/fr/view/` + id + `"`},
		{"/en/view/" + id + "?source=email&campaign=secret-link", fiber.StatusOK, `lang-href="/fr/view/` + id + `?source=email&amp;campaign=secret-link"`},
		{"/fr/view/abc?source=email", fiber.StatusBadRequest, `lang-href="/en/view/abc?source=email"`},
		{"/fr/view/" + id, fiber.StatusOK, `lang-href="/en/view/` + id + `"`},
		{"/en/view/%25zz?campaign=secret-link", fiber.StatusBadRequest, `lang-href="/fr/view/%25zz?campaign=secret-link"`},
		{"/fr/view/abc", fiber.StatusBadRequest, `lang-href="/en/view/abc"`},
		{"/en/view/abc", fiber.StatusBadRequest, `lang-href="/fr/view/abc"`},
	}

	for _, tc := range tests {
		resp, err := app.Test(httptest.NewRequest("GET", tc.path, nil))
		if err != nil {
			t.Fatalf("GET %s returned an error: %v", tc.path, err)
		}
		if resp.StatusCode != tc.status {
			t.Errorf("GET %s = %v, want %v", tc.path, resp.StatusCode, tc.status)
		}
		if got := resp.Header.Get("Cache-Control"); got != "no-store, max-age=0" {
			t.Errorf("GET %s Cache-Control = %q, want %q", tc.path, got, "no-store, max-age=0")
		}
		body, _ := io.ReadAll(resp.Body)
		if !strings.Contains(string(body), tc.want) {
			t.Errorf("GET %s did not contain %q", tc.path, tc.want)
		}
	}
}

func TestCreateAppLanguageSwitchKeepsTheSameView(t *testing.T) {
	t.Parallel()

	app := CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})
	tests := []struct {
		language string
		other    string
		id       string
	}{
		{"en", "fr", "81b81595-3b05-4615-bf03-435c2d190866"},
		{"fr", "en", "88120f36-9cad-43e0-b100-44251e04d29a"},
	}

	for _, tc := range tests {
		path := "/" + tc.language + "/view/" + tc.id
		resp, err := app.Test(httptest.NewRequest("GET", path, nil))
		if err != nil {
			t.Fatalf("GET %s returned an error: %v", path, err)
		}
		if resp.StatusCode != fiber.StatusOK {
			t.Errorf("GET %s = %d, want %d", path, resp.StatusCode, fiber.StatusOK)
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("reading GET %s response: %v", path, err)
		}
		page := string(body)
		if want := `lang-href="/` + tc.other + `/view/` + tc.id + `"`; !strings.Contains(page, want) {
			t.Errorf("GET %s does not switch to the same view: missing %q", path, want)
		}
		if want := `const viewId = "` + tc.id + `";`; !strings.Contains(page, want) {
			t.Errorf("GET %s does not retrieve the view identified by its URL: missing %q", path, want)
		}
	}
}

func TestCreateAppSecurityTxtProvidesBothLanguageVersions(t *testing.T) {
	t.Parallel()

	app := CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})
	tests := []struct {
		path      string
		otherLink string
		canonical string
	}{
		{"/.well-known/security.txt", "# French version: https://encrypted-message.cdssandbox.xyz/fr/.well-known/security.txt", "Canonical: https://encrypted-message.cdssandbox.xyz/.well-known/security.txt"},
		{"/fr/.well-known/security.txt", "# Version anglaise : https://encrypted-message.cdssandbox.xyz/.well-known/security.txt", "Canonical: https://encrypted-message.cdssandbox.xyz/fr/.well-known/security.txt"},
	}

	for _, tc := range tests {
		resp, err := app.Test(httptest.NewRequest("GET", tc.path, nil))
		if err != nil {
			t.Fatalf("GET %s returned an error: %v", tc.path, err)
		}
		if resp.StatusCode != fiber.StatusOK {
			t.Errorf("GET %s = %d, want %d", tc.path, resp.StatusCode, fiber.StatusOK)
		}
		if got := resp.Header.Get("Content-Type"); !strings.HasPrefix(got, "text/plain") {
			t.Errorf("GET %s Content-Type = %q, want text/plain", tc.path, got)
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatalf("reading GET %s response: %v", tc.path, err)
		}
		for _, expected := range []string{tc.otherLink, tc.canonical, "Preferred-Languages: en, fr"} {
			if !strings.Contains(string(body), expected) {
				t.Errorf("GET %s does not contain %q", tc.path, expected)
			}
		}
		if strings.Contains(string(body), "<html") {
			t.Errorf("GET %s returned HTML instead of plain text", tc.path)
		}
	}
}

func TestCreateAppLanguageSwitchEscapesInvalidID(t *testing.T) {
	t.Parallel()

	app := CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})

	resp, err := app.Test(httptest.NewRequest("GET", `/en/view/%22%3E%3Cscript%3Ealert(1)%3C%2Fscript%3E`, nil))
	if err != nil {
		t.Fatalf("GET returned an error: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	page := string(body)
	if strings.Contains(page, "<script>alert(1)") {
		t.Errorf("page contains unescaped markup from the id")
	}
	if !strings.Contains(page, `lang-href="/fr/view/%22%3E%3Cscript%3Ealert%281%29%3C%2Fscript%3E"`) {
		start := strings.Index(page, "lang-href=")
		t.Errorf("language link is not a safely escaped path: %s", page[start:start+120])
	}
}

func TestCreateAppUnsupportedLanguageIsNotFound(t *testing.T) {
	t.Parallel()

	app := CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})
	id := "0b6f2a48-5c8e-4d7e-9a53-7c1f1d1d2f10"

	for _, path := range []string{"/xx", "/EN", "/xx/view/" + id} {
		// The address is kept after the other language, so the person can check it there.
		wantLink := `lang-href="/fr` + path + `"`
		resp, err := app.Test(httptest.NewRequest("GET", path, nil))
		if err != nil {
			t.Fatalf("GET %s returned an error: %v", path, err)
		}
		if resp.StatusCode != fiber.StatusNotFound {
			t.Errorf("GET %s = %v, want %v", path, resp.StatusCode, fiber.StatusNotFound)
		}
		body, _ := io.ReadAll(resp.Body)
		page := string(body)
		if strings.Contains(page, `lang="xx"`) || strings.Contains(page, `lang="EN"`) {
			t.Errorf("GET %s rendered an unsupported lang attribute", path)
		}
		if !strings.Contains(page, "Page not found") || !strings.Contains(page, wantLink) {
			t.Errorf("GET %s did not render the English not-found page with %s", path, wantLink)
		}
	}
}

func TestCreateAppNotFoundPageFollowsLanguage(t *testing.T) {
	t.Parallel()

	app := CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})

	tests := []struct {
		path           string
		acceptLanguage string
		lang           string
		want           string
		otherLink      string
	}{
		{"/fr/nope", "", "fr", "Page introuvable", `lang-href="/en/nope"`},
		{"/en/nope", "fr", "en", "Page not found", `lang-href="/fr/nope"`},
		{"/en/a/b/c", "", "en", "Page not found", `lang-href="/fr/a/b/c"`},
		{"/fr/a/b/", "", "fr", "Page introuvable", `lang-href="/en/a/b/"`},
		{"/nope", "", "en", "Page not found", `lang-href="/fr/nope"`},
		{"/nope", "fr-CA,fr;q=0.9", "fr", "Page introuvable", `lang-href="/en/nope"`},
		{"/nope", "de", "en", "Page not found", `lang-href="/fr/nope"`},
		{"/decrypt", "", "en", "Page not found", `lang-href="/fr/decrypt"`},
	}

	for _, tc := range tests {
		req := httptest.NewRequest("GET", tc.path, nil)
		if tc.acceptLanguage != "" {
			req.Header.Set("Accept-Language", tc.acceptLanguage)
		}
		resp, err := app.Test(req)
		if err != nil {
			t.Fatalf("GET %s returned an error: %v", tc.path, err)
		}
		if resp.StatusCode != fiber.StatusNotFound {
			t.Errorf("GET %s = %v, want %v", tc.path, resp.StatusCode, fiber.StatusNotFound)
		}
		body, _ := io.ReadAll(resp.Body)
		page := string(body)
		for _, want := range []string{`<html lang="` + tc.lang + `"`, tc.want, tc.otherLink} {
			if !strings.Contains(page, want) {
				t.Errorf("GET %s (Accept-Language %q) did not contain %q", tc.path, tc.acceptLanguage, want)
			}
		}
	}
}

func TestCreateAppNotFoundLanguageSwitchEscapesPathAndKeepsQuery(t *testing.T) {
	t.Parallel()

	app := CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})

	tests := []struct {
		target string
		want   string
	}{
		{"/en/%22%3E%3Cscript%3Ealert(1)%3C/script%3E", `lang-href="/fr/%22%3E%3Cscript%3Ealert%281%29%3C/script%3E"`},
		{"/en/a%20b%3Fc", `lang-href="/fr/a%20b%3Fc"`},
		{"/en/nope?page=2&x=1", `lang-href="/fr/nope?page=2&amp;x=1"`},
		{"/nope?q=a%20b&q=c+d&flag", `lang-href="/fr/nope?q=a&#43;b&amp;q=c&#43;d&amp;flag"`},
		{"/en/nope?a=%22%3E%3Cscript%3Ealert(1)%3C/script%3E", `lang-href="/fr/nope?a=%22%3E%3Cscript%3Ealert%281%29%3C%2Fscript%3E"`},
		{"/en/nope?a=%0d%0aSet-Cookie:x", `lang-href="/fr/nope?a=%0D%0ASet-Cookie%3Ax"`},
		{"/en/nope?a=%25zz", `lang-href="/fr/nope?a=%25zz"`},
		{"/en/nope?a=" + strings.Repeat("b", 3000), `lang-href="/fr/nope?a=` + strings.Repeat("b", 3000) + `"`},
		{"/en/bad%25zz/path", `lang-href="/fr/bad%25zz/path"`},
		{"/en/a%2Fb/c", `lang-href="/fr/a%2Fb/c"`},
		{"//evil.example/x", `lang-href="/fr//evil.example/x"`},
	}

	for _, tc := range tests {
		resp, err := app.Test(httptest.NewRequest("GET", tc.target, nil))
		if err != nil {
			t.Fatalf("GET %s returned an error: %v", tc.target, err)
		}
		if resp.StatusCode != fiber.StatusNotFound {
			t.Errorf("GET %s = %v, want %v", tc.target, resp.StatusCode, fiber.StatusNotFound)
		}
		body, _ := io.ReadAll(resp.Body)
		page := string(body)
		if !strings.Contains(page, tc.want) {
			start := strings.Index(page, "lang-href=")
			t.Errorf("GET %s: want %s, got %s", tc.target, tc.want, page[start:start+min(80, len(page)-start)])
		}
		if strings.Contains(page, "<script>alert") || strings.Contains(page, "\r\n") && strings.Contains(page, "Set-Cookie") {
			t.Errorf("GET %s leaked unescaped input into the page", tc.target)
		}
		if got := resp.Header.Get("Cache-Control"); !strings.Contains(got, "no-store") {
			t.Errorf("GET %s Cache-Control = %q, want no-store", tc.target, got)
		}
		if resp.Header.Get("Set-Cookie") != "" {
			t.Errorf("GET %s set a cookie from the query", tc.target)
		}
	}
}

func TestReescapeQuery(t *testing.T) {
	t.Parallel()

	tests := []struct{ in, want string }{
		{"", ""},
		{"a=1", "?a=1"},
		{"b=2&a=1", "?b=2&a=1"},
		{"a=1&a=2", "?a=1&a=2"},
		{"flag", "?flag"},
		{"a=b%20c", "?a=b+c"},
		{"a=%26b%3Dc", "?a=%26b%3Dc"},
		{"a=%25zz", "?a=%25zz"},
		{"%25zz=1", "?%25zz=1"},
		{strings.Repeat("a", 3000), "?" + strings.Repeat("a", 3000)},
		{"a=%zz", "?a=%25zz"},
		{"bad%", "?bad%25"},
		{"a=%zz&b=1", "?a=%25zz&b=1"},
	}
	for _, tc := range tests {
		if got := reescapeQuery([]byte(tc.in)); got != tc.want {
			t.Errorf("reescapeQuery(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestReescapePath(t *testing.T) {
	t.Parallel()

	tests := []struct{ in, want string }{
		{"/nope", "/nope"},
		{"/a/b/", "/a/b/"},
		{"/a%20b", "/a%20b"},
		{"/a%2Fb", "/a%2Fb"},
		{"/caf%C3%A9", "/caf%C3%A9"},
		{"/bad%25zz", "/bad%25zz"},
		{"/bad%25zz%20path", "/bad%25zz%20path"},
		{"/bad%zz", "/bad%25zz"},
		{"/bad%zz%20path", "/bad%25zz%20path"},
		{"/bad%zz/valid%2Fsegment", "/bad%25zz/valid%2Fsegment"},
	}
	for _, tc := range tests {
		if got := reescapePath(tc.in); got != tc.want {
			t.Errorf("reescapePath(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestCreateAppRendersInMemoryLanguageSwitch(t *testing.T) {
	t.Parallel()

	app := CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})

	for _, lang := range []string{"en", "fr"} {
		resp, err := app.Test(httptest.NewRequest("GET", "/"+lang, nil))
		if err != nil {
			t.Fatalf("GET /%s returned an error: %v", lang, err)
		}
		body, _ := io.ReadAll(resp.Body)
		page := string(body)

		// The language switch fetches the other rendering in the same document and
		// keeps every sensitive field in page memory rather than storage or the URL.
		for _, want := range []string{
			`let lang = "` + lang + `";`,
			`signal: controller.signal`,
			`new AbortController()`,
			`if (languageSwitchStage) languageSwitchStage.remove();`,
			`languageSwitchStage = stagedMain;`,
			`if (languageSwitchStage === stagedMain) languageSwitchStage = null;`,
			`response.status !== 400 && response.status !== 404`,
			`event.preventDefault();`,
			`renderLanguage(target);`,
			`"secret", "optional_pass", "ttl", "link"`,
			`if (field) values[id] = $(field).val();`,
			`if (field) $(field).val(value);`,
			`await waitForFields(stagedMain);`,
			`let retrievedSecret = "";`,
			`let hasRetrievedSecret = false;`,
			`let retrievedSecretNeedsPassword = false;`,
			`let hasRevealedSecret = false;`,
			`let revealedSecret = "";`,
			`let retrievalStatus = "idle";`,
			`retrievalStatus = "pending";`,
			`retrievalStatus = "success";`,
			`retrievalStatus = "error";`,
			`if (hasRevealedSecret) values.secret = revealedSecret;`,
			`retrievedSecret = state.retrievedSecret;`,
			`retrievedSecretNeedsPassword = state.retrievedSecretNeedsPassword;`,
			`hasRevealedSecret = state.hasRevealedSecret;`,
			`revealedSecret = state.revealedSecret;`,
			`const mergeRetrievalResult = (state) => {`,
			`state.retrievalStatus !== "pending" || retrievalStatus === "pending"`,
			`state.hasRetrievedSecret = hasRetrievedSecret;`,
			`state.retrievedSecret = retrievedSecret;`,
			`state.hidden["confirm-div"] = true;`,
			`state.hidden["404-div"] = retrievalStatus !== "error";`,
			`state.hidden["secret-div"] = retrievalStatus !== "success" || !hasRevealedSecret;`,
			`state.hidden["decrypt-div"] = retrievalStatus !== "success" || !retrievedSecretNeedsPassword;`,
			`if (hasRevealedSecret) state.values.secret = revealedSecret;`,
			`mergeRetrievalResult(state);`,
			`if (decrypt && retrievedSecretNeedsPassword && retrievedSecret) decrypt.classList.remove("d-none");`,
			`if (hasRetrievedSecret) {`,
			`const state = capturePageState();`,
			`stagedMain.hidden = true;`,
			`currentMain.append(stagedMain);`,
			`await waitForFields(stagedMain);`,
			`restorePageState(stagedMain, state, false);`,
			`currentMain.replaceChildren(...Array.from(stagedMain.childNodes));`,
			`$(main).find("#burn-btn").data("id", state.burnId);`,
			`const header = document.createElement("gcds-header");`,
			`currentHeader.replaceWith(header);`,
			`linkReadOnly: main.querySelector("#link")?.readOnly`,
			`if (link && state.linkReadOnly !== undefined) link.readOnly = state.linkReadOnly;`,
			`history.pushState(null, "", targetUrl.pathname + targetUrl.search + targetUrl.hash);`,
			`window.addEventListener("popstate"`,
			`event.ctrlKey`,
			`headers: { Accept: "text/html" }`,
		} {
			if !strings.Contains(page, want) {
				t.Errorf("GET /%s did not contain %q", lang, want)
			}
		}
		if !strings.Contains(page, `retrievedSecret = data.body;`) {
			t.Errorf("GET /%s does not retain a retrieved secret in page memory across a language render", lang)
		}
		if got := strings.Count(page, `retrieveEncryption(viewId)`); got != 1 {
			t.Errorf("GET /%s invokes one-time retrieval %d times, want exactly once", lang, got)
		}
		captureState := strings.Index(page, `const state = capturePageState();`)
		stageContent := strings.Index(page, `currentMain.append(stagedMain);`)
		waitForFields := strings.Index(page, `await waitForFields(stagedMain);`)
		mergeResult := strings.Index(page, `mergeRetrievalResult(state);`)
		restoreState := strings.Index(page, `restorePageState(stagedMain, state, false);`)
		swapContent := strings.Index(page, `currentMain.replaceChildren(...Array.from(stagedMain.childNodes));`)
		if captureState < 0 || stageContent <= captureState || waitForFields <= stageContent || mergeResult <= waitForFields || restoreState <= mergeResult || swapContent <= restoreState {
			t.Errorf("GET /%s does not prepare and restore the translated page state before replacing the visible content", lang)
		}

		// Secret content and passwords must stay out of browser storage and URL state.
		for _, unwanted := range []string{
			`localStorage`,
			`sessionStorage`,
			`window.confirm(`,
		} {
			if strings.Contains(page, unwanted) {
				t.Errorf("GET /%s unexpectedly contained %q", lang, unwanted)
			}
		}
	}
}

func TestCreateAppLanguageSwitchFieldWaitIsBounded(t *testing.T) {
	t.Parallel()

	app := CreateApp(&encryption.NullEncryption{}, &storage.NullBackend{})

	for _, lang := range []string{"en", "fr"} {
		resp, err := app.Test(httptest.NewRequest("GET", "/"+lang, nil))
		if err != nil {
			t.Fatalf("GET /%s returned an error: %v", lang, err)
		}
		body, _ := io.ReadAll(resp.Body)
		page := string(body)

		// Fields rendered without a shadow root must count as ready, the wait must
		// use the custom element definitions, and hitting the limit must be logged.
		for _, want := range []string{
			`field.shadowRoot?.querySelector(fieldControls) || field.querySelector(fieldControls)`,
			`customElements.get(field.localName)`,
			`customElements.whenDefined(tag)`,
			`console.warn("Language switch: form fields were not ready after `,
		} {
			if !strings.Contains(page, want) {
				t.Errorf("GET /%s did not contain %q", lang, want)
			}
		}
		if strings.Contains(page, `field.shadowRoot && field.shadowRoot.querySelector("input, textarea, select")`) {
			t.Errorf("GET /%s still requires a shadow root for a field to be ready", lang)
		}
	}
}
