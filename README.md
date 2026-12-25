# flow

Narzędzie terminalowe w Go, które prowadzi Claude Code przez plan, implementację, testy, review i poprawki w Dev Containerze. Do głównego brancha nic nie trafia bez zgody człowieka.

## Stan prac

Działa cała droga w terminalu: plan, implementacja, testy, review, poprawki, zgoda człowieka i merge. Sprawdzona jest z atrapą Claude'a w prawdziwym kontenerze, a z prawdziwym Claude'em jeszcze nie. Brakuje TUI.

| Pakiet | Co robi |
|---|---|
| `internal/state` | `state.json`, artefakty zadania, blokada katalogu roboczego, reguły przejść |
| `internal/config` | konfiguracja użytkownika i projektu |
| `internal/auth` | logowanie za interfejsem `Provider`; jedyna implementacja to subskrypcja |
| `internal/engine` | maszyna stanów i pętla; `ports.go` opisuje, czego silnik potrzebuje od kontenera, Gita i Claude'a |
| `internal/gitx` | repozytorium na hoście: odcisk kodu, import commitów agenta, merge |
| `internal/trust` | zatwierdzanie konfiguracji projektu i kontenera (`flow trust`) |
| `internal/devcontainer` | kontener i osobne repozytorium agenta |
| `internal/claude` | wywołania Claude Code, podanie tokenu, odczyt strumienia zdarzeń, prompty |
| `internal/repos` | lista znanych repozytoriów i stany ich zadań |
| `internal/cli` | komendy, potwierdzenia człowieka, wypisywanie stanu |
| `internal/termtext` | usuwa z logów sekwencje sterujące terminala |

## Uruchomienie

Potrzebne są: Go 1.25, git 2.38, Docker i [devcontainer CLI](https://github.com/devcontainers/cli) (`npm install -g @devcontainers/cli`), wszystkie w tej lub nowszej wersji. W kontenerze projektu musi być Claude Code 2.1.259 lub nowszy.

```sh
go build -o flow ./cmd/flow
./flow --help
```

Komendy działają na repozytorium z bieżącego katalogu albo z podanego przez `--repo <ścieżka>`. `flow status --all` pokazuje zadania ze wszystkich repozytoriów, w których był wykonany `flow trust`, i działa z dowolnego katalogu.

Kody wyjścia: 0 sukces, 1 błąd albo zatrzymana praca, 2 złe użycie, 3 w katalogu działa już inny proces flow, 130 przerwane przez użytkownika.

## Bezpieczeństwo

Agent pracuje w kontenerze bez pytania o zgodę na komendy, więc granicą jest kontener i to, co do niego wpuścisz.

`flow up` odmawia konfiguracji, która oddaje agentowi hosta: `privileged`, gniazda Dockera, całego katalogu domowego, `initializeCommand`, Docker Compose oraz osobnego montowania części katalogu projektu. Świadomy wyjątek to `"allow_unsafe_container": true` w `~/.config/flow/config.json`; wyłącza wszystkie te odmowy naraz. Katalogów flow i prawdziwego `.git` kontener nie dostanie nawet wtedy, chyba że wpuścisz do niego cały katalog domowy.

**Wersja Claude Code.** Feature `claude-code` instaluje zawsze najnowszą wersję. Żeby ją przypiąć, zainstaluj Claude Code w Dockerfile i wyłącz aktualizacje w `devcontainer.json`:

```dockerfile
RUN npm install -g @anthropic-ai/claude-code@X.Y.Z
```

```json
"containerEnv": { "DISABLE_AUTOUPDATER": "1" }
```

**Ruch wychodzący.** Domyślnie kontener ma pełny dostęp do internetu, więc agent może wysłać na zewnątrz kod i token. Możesz to ograniczyć zaporą, na przykład według [`init-firewall.sh`](https://github.com/anthropics/claude-code/blob/main/.devcontainer/init-firewall.sh) z repozytorium Claude Code. Zapora w kontenerze wymaga uprawnień `NET_ADMIN` i `NET_RAW`, a użytkownik z `sudo` może ją zdjąć. Potrzebne adresy opisuje [dokumentacja](https://code.claude.com/docs/en/network-config#network-access-requirements), a do tego dochodzą rejestry pakietów Twojego projektu.

**Główny branch.** flow pyta o zgodę przed merge, ale nie pilnuje zdalnego repozytorium. Włącz na GitHubie ochronę głównego brancha (Settings > Rules lub Branches): wymagany pull request i zakaz force push. Nie wkładaj do kontenera kluczy SSH ani tokenu GitHuba.

**Token.** `flow login` zapisuje roczny token z `claude setup-token` w pęku kluczy macOS, a na Linuksie w pliku z prawami 0600. Do kontenera trafia tylko przez stdin, a w logach flow jest zastąpiony gwiazdkami. W czasie pracy agenta jest w środowisku procesu `claude`, więc agent może go odczytać. Gdy podejrzewasz wyciek, unieważnij go w ustawieniach swojego konta na claude.ai, utwórz nowy przez `claude setup-token` i uruchom `flow login`. Samo usunięcie tokenu z komputera go nie unieważnia.

**Koszty.** flow używa tylko subskrypcji i przerywa fazę, gdy Claude zgłosi inny sposób logowania. Po wyczerpaniu limitu Claude Code może korzystać z płatnych usage credits, jeśli masz je włączone. Sprawdzisz i wyłączysz je w [Settings > Usage](https://claude.ai/settings/usage).

## Testy

```sh
go test ./...
```

Próby w prawdziwym kontenerze są domyślnie wyłączone. Używają atrapy Claude'a i usuwają tylko kontenery i obrazy, które same utworzyły:

```sh
FLOW_E2E=1 go test -run TestE2E ./internal/devcontainer ./internal/cli
```
