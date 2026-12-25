# flow

Narzędzie terminalowe w Go, które prowadzi Claude Code przez plan, implementację, testy, review i poprawki w Dev Containerze. Do głównego brancha nic nie trafia bez zgody człowieka.

## Stan prac

Gotowy jest silnik, komendy CLI, zatwierdzanie konfiguracji, praca z Gitem i kontener. Brakuje modułu Claude'a i TUI, więc `plan`, `approve`, `verify`, `rework` i `resume` jeszcze odmawiają.

| Pakiet | Co robi |
|---|---|
| `internal/state` | `state.json`, artefakty zadania, blokada katalogu roboczego, reguły przejść |
| `internal/config` | konfiguracja użytkownika i projektu |
| `internal/auth` | logowanie za interfejsem `Provider`; jedyna implementacja to subskrypcja |
| `internal/engine` | maszyna stanów i pętla; `ports.go` opisuje, czego silnik potrzebuje od kontenera, Gita i Claude'a |
| `internal/gitx` | repozytorium na hoście: odcisk kodu, import commitów agenta, merge |
| `internal/trust` | zatwierdzanie konfiguracji projektu i kontenera (`flow trust`) |
| `internal/devcontainer` | kontener i osobne repozytorium agenta |
| `internal/cli` | komendy, potwierdzenia człowieka, wypisywanie stanu |
| `internal/termtext` | usuwa z logów sekwencje sterujące terminala |

## Uruchomienie

Potrzebne są: Go 1.25, git 2.38, Docker i [devcontainer CLI](https://github.com/devcontainers/cli) (`npm install -g @devcontainers/cli`), wszystkie w tej lub nowszej wersji. W kontenerze projektu musi być Claude Code 2.1.259 lub nowszy.

```sh
go build -o flow ./cmd/flow
./flow --help
```

Kody wyjścia: 0 sukces, 1 błąd albo zatrzymana praca, 2 złe użycie, 3 w katalogu działa już inny proces flow, 130 przerwane przez użytkownika.

## Testy

```sh
go test ./...
```

Próba w prawdziwym kontenerze jest domyślnie wyłączona. Usuwa tylko kontenery i obrazy, które sama utworzyła:

```sh
FLOW_E2E=1 go test -run TestE2E ./internal/devcontainer
```
