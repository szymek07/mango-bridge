# mango-bridge

Łączy programy na komputerze (WSJT-X, WaveLogGate, logger) z radiem za Mango z `mango-remote` albo za Yaesu
SCU-LAN10: CAT po TCP lub przez wirtualny port szeregowy, port zgodny z rigctld (Hamlib) oraz dźwięk przez
wirtualne urządzenia audio.
Działa na Linuksie, macOS i Windows.

## Co jest sprawdzone

Bez radia: prawdziwy serwer `mango-remote`, symulowane FT-710, Hamlib 4.7.2 oraz `ft8sim` i `jt9` z WSJT-X.

| | CAT | Port szeregowy | Dźwięk (FT8 w obie strony) |
|---|---|---|---|
| Linux | tak, także port rigctld | tak | tak (PulseAudio) |
| Windows | tak, pod Wine | tak, pod Wine | tak, pod Wine |
| macOS | tylko kompilacja | tylko kompilacja | tylko kompilacja |

Port rigctld sprawdzony klientem Hamlib (`rigctl -m 2`) i poleceniami, które według kodu źródłowego wysyła
WaveLogGate 2.

Nie sprawdzone: prawdziwe radio, oryginalny SCU-LAN10, prawdziwy WaveLogGate, prawdziwy Windows z VB-CABLE
i com0com, PipeWire.

## Pobieranie

Gotowe paczki dla wszystkich systemów są na stronie **Releases** repozytorium, razem z sumami `SHA256SUMS`.

## 1. Wirtualne urządzenia audio

- **Linux:** `sudo apt install pulseaudio-utils` (także z PipeWire). Urządzenia tworzy i usuwa mostek.
- **macOS:** `brew install blackhole-2ch blackhole-16ch`, potem restart. Przy pierwszym uruchomieniu pozwól
  terminalowi na dostęp do mikrofonu, inaczej mostek nie usłyszy WSJT-X.
- **Windows:** dwa różne kable z [vb-audio.com/Cable](https://vb-audio.com/Cable/): VB-CABLE i drugi,
  np. VB-CABLE A+B albo Hi-Fi CABLE. Potem restart.

Mostek sam wybiera kable i nigdy nie sięga po prawdziwą kartę dźwiękową. Gdy kabli brakuje, działa sam CAT.

## 2. Logowanie

Zapisz dane z Mango w `~/.config/mango-remote/credentials` (Windows:
`C:\Users\NAZWA\.config\mango-remote\credentials`): użytkownik w 1. linii, hasło w 2. Na Linuksie i macOS:
`chmod 600 ~/.config/mango-remote/credentials`. Zamiast pliku można ustawić `SCU_USER` i `SCU_PASS`.

## 3. Uruchomienie

Zamknij POTACAT i inne programy połączone z Mango, bo mostek przejmie ich sesję. Potem:

```sh
mango-bridge --host ADRES_MANGO
```

Strona statusu: <http://127.0.0.1:4580/> (częstotliwość, poziomy, dziennik, wyłączenie nadawania,
„Połącz teraz”, gdy mostek czeka po utracie sesji).
Opcje można zapisać na stałe w pliku, wzór: `config.example`.

## 4. WSJT-X

| Pole | Wartość |
|---|---|
| Radio → Rig | Yaesu FT-710 |
| Radio → Serial Port | `127.0.0.1:4532`, wpisane ręcznie |
| Radio → PTT Method | CAT |
| Radio → Mode | Data/Pkt |
| Audio → Input | Linux: `Mango-RX`; macOS: `BlackHole 2ch`; Windows: `CABLE Output` |
| Audio → Output | Linux: `Mango-TX`; macOS: `BlackHole 16ch`; Windows: `CABLE-A Input` lub `Hi-Fi Cable Input` |

Dokładne nazwy wejścia i wyjścia mostek podaje w dzienniku i na stronie statusu. Nie wybieraj „Hamlib NET
rigctl”: na tym porcie jest surowy CAT. Uruchom mostek przed WSJT-X.

## WaveLogGate i inne programy wymagające rigctld

Mostek udaje też rigctld z Hamlib, na porcie `127.0.0.1:4534`. W WaveLogGate wybierz **Hamlib**
(nie Internal), host `127.0.0.1`, port `4534`. Osobny rigctld nie jest potrzebny.

Ten port czyta i ustawia częstotliwość, tryb i split (także QSY z Wavelog), ale **nigdy nie nadaje**:
PTT, strojenie i zmiana mocy dostają błąd. Podczas nadawania (np. FT8 z WSJT-X) zmiana częstotliwości z tego
portu jest odrzucana. Tryby cyfrowe z QSY (FT8, FT4, DIGI itp.) stają się DATA-U, a SSB to LSB poniżej 10 MHz
i USB powyżej.

Programy z ustawieniem „Hamlib NET rigctl” też mogą się tu łączyć, ale nie dostaną PTT; WSJT-X ustawiaj
jak w punkcie 4.

## macOS: pierwsze uruchomienie

Wersja na macOS nie była jeszcze uruchomiona na prawdziwym Macu. Wymaga macOS 13 lub nowszego. Paczka
`macos-arm64` jest dla Apple Silicon (M1 i nowsze), `macos-amd64` dla Intela.

1. Program nie ma podpisu Apple Developer, więc po pobraniu z sieci system może go zablokować. Odblokowanie:

   ```sh
   tar xzf mango-bridge-macos-arm64.tar.gz
   cd mango-bridge-macos-arm64
   xattr -dr com.apple.quarantine .
   ```

2. Sprawdź, czy widać oba BlackHole (ten test nie łączy się z radiem): `./mango-bridge --list-devices`
3. Uruchom z dziennikiem: `./mango-bridge --host ADRES_MANGO -v`
4. Zgodę na mikrofon (Ustawienia → Prywatność i ochrona → Mikrofon) musi mieć i terminal, i WSJT-X.
   Bez zgody dla terminala nadawanie nie ma dźwięku, bez zgody dla WSJT-X wodospad jest pusty.
5. Nie włączaj `--allow-tx`, dopóki odbiór nie działa poprawnie.

## 5. Nadawanie

Domyślnie zablokowane. Przed włączeniem (`--allow-tx`):

1. W radiu: źródło modulacji dla trybu DATA na USB, tuner włączony. W Mango: `allow_tx`.
2. Pierwsza próba na sztuczne obciążenie i z małą mocą.
3. Poziom ustaw suwakiem „Pwr” w WSJT-X lub `--tx-gain`, tak aby ALC ledwo reagowało.

Mango kończy nadawanie po `max_tx` (90 s), więc FT8 i FT4 działają, a WSPR z WSJT-X (110 s) nie; do niego
służy beacon w mango-remote.

## Opcje

| Opcja | Domyślnie | Znaczenie |
|---|---|---|
| `--host`, `--port` | `SCU_HOST`, 50000 | adres i port sterowania; CAT i audio są na dwóch następnych |
| `--cat-listen` | `127.0.0.1:4532` | CAT dla programów; bez hasła, więc nie wystawiaj do sieci |
| `--rigctld-listen` | `127.0.0.1:4534` | rigctld dla WaveLogGate itp., bez nadawania; puste wyłącza |
| `--cat-serial` | | dodatkowo port szeregowy: link (`~/.mango-cat`) albo koniec pary com0com (`COM20`) |
| `--baud` | 115200 | CAT-1 RATE radia (FTDX10/101: 38400); mango-remote używa własnego ustawienia |
| `--allow-tx`, `--max-tx` | wyłączone, `90s` | nadawanie i jego najdłuższy czas |
| `--rx-device`, `--tx-device` | automatycznie | inne urządzenia; nazwy podaje `--list-devices` |
| `--rx-gain`, `--tx-gain` | 0 | poziomy w dB |
| `--buffer` | `200ms` | bufor odbioru; więcej przy słabej sieci |
| `--no-audio` | | sam CAT |
| `--web` | `127.0.0.1:4580` | strona statusu; puste wyłącza |
| `--config` | `~/.config/mango-bridge/config` | plik z opcjami |
| `-v` | | każda komenda CAT w dzienniku |

Na Windows przy com0com mostek używa jednego końca pary (np. `COM20`), a program drugiego (np. `COM21`).

## Zachowanie

- Z mostka może korzystać kilka programów naraz; nadaje najwyżej jeden, wyłączyć nadawanie może każdy.
- Bez `--allow-tx` komendy nadawania (PTT, CW, strojenie) dostają odpowiedź `?;` i nie trafiają do radia.
- Dźwięk z programu idzie do radia tylko przy włączonym PTT.
- `TX0;` wychodzi, gdy nadający program się rozłączy, po `--max-tx`, przy zatrzymaniu mostka i po każdym
  połączeniu z Mango. Po zerwaniu połączenia mostek nie wznawia nadawania. Na Windows rozłączenie programu
  na porcie COM widać tylko wtedy, gdy ustawia on linię DTR; inaczej działa limit czasu.
- Zgubione pakiety są zastępowane ciszą, żeby czas się zgadzał, a różnicę zegarów radia i komputera mostek
  wyrównuje (najwyżej 300 ppm, czyli poniżej 0,5 Hz przy 1500 Hz).
- Mango obsługuje jednego klienta naraz, a nowe logowanie zabiera mu sesję. Żeby dwa mostki (albo mostek
  i POTACAT) nie wypychały się co minutę, mostek po utracie sesji łączy się po 2 s, po drugiej utracie w ciągu
  10 minut czeka 2 minuty, a po trzeciej przestaje się łączyć sam. Wtedy zamknij drugi program i kliknij
  **Połącz teraz** na stronie statusu albo uruchom mostek ponownie. Tak samo liczą się restarty mango-remote
  i przerwy w sieci, bo z zewnątrz wyglądają tak samo.
- Binarne odpowiedzi CAT (np. lista pamięci `E8;`) nie są obsługiwane.

## Budowanie i testy

```sh
go build .            # inny system: GOOS=windows GOARCH=amd64 go build .
./dist.sh             # paczki dla wszystkich systemów
go test ./...
test/e2e.py --server PATH/mango-remote --bridge ./mango-bridge   # CAT i rigctld; potrzebne socat i rigctl
test/takeover.py --server PATH/mango-remote --bridge ./mango-bridge   # dwa mostki naraz; ok. 2 min
test/ft8.py --server PATH/mango-remote --bridge ./mango-bridge   # dźwięk; potrzebne ft8sim, jt9, pacat
```

Testy korzystają z katalogu `../mango-remote`.

## Wydania

Wydanie robi GitHub Actions (`.github/workflows/release.yml`) po wypchnięciu tagu zaczynającego się od `v`:
sprawdza kod dla trzech systemów, uruchamia testy, buduje paczki przez `dist.sh` i publikuje je w Releases.

```sh
git push                    # najpierw zmiany na main
git tag v0.1.1              # kolejny numer wersji
git push origin v0.1.1
```

Postęp widać w zakładce **Actions**. Gdy przebieg nie ruszył, tag można wypchnąć jeszcze raz:

```sh
git push origin :v0.1.1     # usuwa tag na GitHubie
git push origin v0.1.1
```

Jeśli przebieg się nie udał, a Release już powstał, usuń go na GitHubie, zanim wypchniesz tag ponownie.

Do `git push` GitHub nie przyjmuje hasła do konta, tylko token (Settings → Developer settings → Personal access
tokens). Token „fine-grained” potrzebuje uprawnień **Contents** i **Workflows**: Read and write.

Licencja: GPL-3.0-or-later (protokół na podstawie `testclient.py` z mango-remote). Wersja na macOS zawiera
purego (Apache-2.0).
