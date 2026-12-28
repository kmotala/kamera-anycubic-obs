# Kamera Anycubic dla OBS i Streamlabs

Mały program na Windows, który pokazuje obraz z kamery drukarki Anycubic (Kobra S1, Kobra X) w OBS i Streamlabs. Łączy się z drukarką bezpośrednio w sieci domowej, w **trybie LAN**. Nie korzysta z chmury ani z konta Anycubic i nie wysyła niczego do internetu.

Projekt nieoficjalny, niezwiązany z firmą Anycubic.

Gotowy program: [Releases](../../releases).

## Uruchomienie

1. Na ekranie drukarki włącz **tryb LAN** (ustawienia, sieć). W tym trybie drukarka rozłącza się z chmurą Anycubic, więc aplikacja w telefonie jej nie widzi. Tryb można w każdej chwili wyłączyć.
2. Uruchom `KameraAnycubicOBS.exe`. Program nie ma podpisu cyfrowego, więc Windows może pokazać ostrzeżenie.
3. W panelu, który otworzy się w przeglądarce, kliknij **Znajdź drukarki w sieci**, dodaj drukarkę i sprawdź **Podgląd**.

Okno programu musi być otwarte, dopóki używasz kamery.

## OBS i Streamlabs

1. Dodaj **Źródło multimediów** (Media Source).
2. Odznacz **Plik lokalny**.
3. W polu **Wejście** wklej adres z panelu, na przykład `http://127.0.0.1:18980/cam/kobra-s1.flv`, a w polu **Format wejścia** wpisz `flv`.

Zamiast tego możesz dodać **Źródło przeglądarki** z adresem `/view/...` i rozmiarem 1280 × 720.

## Gdy nie ma obrazu

- Panel pokazuje przyczynę przy każdej kamerze.
- Drukarka i komputer muszą być w tej samej sieci, nie w sieci dla gości.
- Po zmianie adresu IP usuń drukarkę z panelu i dodaj ją ponownie.

## Budowanie

```
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o KameraAnycubicOBS.exe .
```

Testy (`go test ./...`) działają na Linuksie z zainstalowanym ffmpeg i używają symulowanych drukarek.

Ustawienia są w `%APPDATA%\KameraAnycubicLAN`. Biblioteki: mpegts.js (Apache-2.0), Eclipse Paho MQTT Go (EPL-2.0 / EDL-1.0), gorilla/websocket (BSD-2-Clause), golang.org/x (BSD-3-Clause).
