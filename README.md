# flow

Narzędzie terminalowe w Go, które prowadzi Claude Code przez plan, implementację, testy, review i poprawki w Dev Containerze. Do głównego brancha nic nie trafia bez zgody człowieka.

## Stan prac

Gotowy jest silnik, testowany na atrapach. Narzędzia nie da się jeszcze uruchomić.

| Pakiet | Co robi |
|---|---|
| `internal/state` | `state.json`, artefakty zadania, blokada katalogu roboczego, reguły przejść |
| `internal/config` | konfiguracja użytkownika i projektu |
| `internal/auth` | logowanie za interfejsem `Provider`; jedyna implementacja to subskrypcja |
| `internal/engine` | maszyna stanów i pętla; `ports.go` opisuje, czego silnik potrzebuje od kontenera, Gita i Claude'a |

Brakuje modułów kontenera, Gita i Claude'a, zatwierdzania (`flow trust`), komend CLI i TUI.

## Testy

```sh
go test ./...
```
