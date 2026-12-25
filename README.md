# flow

Narzędzie terminalowe w Go, które prowadzi Claude Code przez plan, implementację, testy, review i poprawki w Dev Containerze. Do głównego brancha nic nie trafia bez zgody człowieka.

## Stan prac

Gotowy jest silnik i komendy CLI, testowane na atrapach. Agenta nie da się jeszcze uruchomić: działają `login`, `status`, `cancel`, `edit-plan`, `reset-loops` i `reset`, a pozostałe komendy odmawiają, bo czekają na brakujące moduły.

| Pakiet | Co robi |
|---|---|
| `internal/state` | `state.json`, artefakty zadania, blokada katalogu roboczego, reguły przejść |
| `internal/config` | konfiguracja użytkownika i projektu |
| `internal/auth` | logowanie za interfejsem `Provider`; jedyna implementacja to subskrypcja |
| `internal/engine` | maszyna stanów i pętla; `ports.go` opisuje, czego silnik potrzebuje od kontenera, Gita i Claude'a |
| `internal/cli` | komendy, potwierdzenia człowieka, wypisywanie stanu |
| `internal/termtext` | usuwa z logów sekwencje sterujące terminala |

Brakuje modułów kontenera, Gita i Claude'a, zatwierdzania (`flow trust`) i TUI.

## Uruchomienie

Potrzebny jest Go 1.25 lub nowszy.

```sh
go build -o flow ./cmd/flow
./flow --help
```

Kody wyjścia: 0 sukces, 1 błąd albo zatrzymana praca, 2 złe użycie, 3 w katalogu działa już inny proces flow, 130 przerwane przez użytkownika.

## Testy

```sh
go test ./...
```
