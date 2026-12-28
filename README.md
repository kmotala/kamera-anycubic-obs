# Kamera Anycubic dla OBS i Streamlabs

**Polski** | [English](#anycubic-camera-for-obs-and-streamlabs)

Mały program na Windows, który pokazuje obraz z kamery drukarki Anycubic (Kobra S1, Kobra X) w OBS i Streamlabs. Łączy się z drukarką bezpośrednio w sieci domowej, w **trybie LAN**. Nie korzysta z chmury ani z konta Anycubic i nie wysyła niczego do internetu.

Projekt nieoficjalny, niezwiązany z firmą Anycubic.

Gotowy program: plik ZIP w [Releases](../../releases).

## Uruchomienie

1. Na ekranie drukarki włącz **tryb LAN** (ustawienia, sieć). W tym trybie drukarka rozłącza się z chmurą Anycubic, więc aplikacja w telefonie jej nie widzi. Tryb można w każdej chwili wyłączyć.
2. Rozpakuj pobrany plik ZIP i uruchom `KameraAnycubicOBS.exe`. Program nie ma podpisu cyfrowego, więc Windows może pokazać ostrzeżenie.
3. W panelu, który otworzy się w przeglądarce, kliknij **Znajdź drukarki w sieci**, dodaj drukarkę i sprawdź **Podgląd**.

Okno programu musi być otwarte, dopóki używasz kamery. Panel działa po polsku i angielsku, język zmienisz przyciskami **PL** i **EN** w prawym górnym rogu.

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

Ustawienia są w `%APPDATA%\KameraAnycubicLAN`.

## Licencja

[MIT](LICENSE). Użyte biblioteki mają własne licencje: mpegts.js (Apache-2.0), Eclipse Paho MQTT Go (EPL-2.0 / EDL-1.0), gorilla/websocket (BSD-2-Clause), golang.org/x (BSD-3-Clause).

---

# Anycubic camera for OBS and Streamlabs

[Polski](#kamera-anycubic-dla-obs-i-streamlabs) | **English**

A small Windows program that shows the camera picture of an Anycubic printer (Kobra S1, Kobra X) in OBS and Streamlabs. It connects to the printer directly over your home network, in **LAN mode**. It does not use Anycubic's cloud or an Anycubic account, and it sends nothing to the internet.

This is an unofficial project, not affiliated with Anycubic. The panel is in English and Polish; switch with the **EN** and **PL** buttons in its top right corner.

Ready-made program: the ZIP file in [Releases](../../releases).

## Getting started

1. Turn on **LAN mode** on the printer's screen (settings, network). In this mode the printer disconnects from Anycubic's cloud, so the phone app cannot see it. You can turn the mode off at any time.
2. Unpack the downloaded ZIP file and run `KameraAnycubicOBS.exe`. The program is not digitally signed, so Windows may show a warning.
3. A panel opens in your browser. Click **Find printers on the network**, add your printer and check the picture with **Preview**.

Keep the program window open for as long as you use the camera.

## Adding it to OBS and Streamlabs

1. Add a **Media Source**.
2. Untick **Local File**.
3. Paste the address from the panel into **Input**, for example `http://127.0.0.1:18980/cam/kobra-s1.flv`, and type `flv` into **Input Format**.

You can also add a **Browser Source** with the `/view/...` address, sized 1280 × 720.

## If there is no picture

- The panel shows the reason next to each camera.
- The printer and the computer must be on the same network, not on a guest network.
- If the printer's IP address changes, remove the printer from the panel and add it again.

## Building

```
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o KameraAnycubicOBS.exe .
```

The tests (`go test ./...`) run on Linux with ffmpeg installed and use simulated printers.

Settings are kept in `%APPDATA%\KameraAnycubicLAN`.

## License

[MIT](LICENSE). The libraries used have their own licenses: mpegts.js (Apache-2.0), Eclipse Paho MQTT Go (EPL-2.0 / EDL-1.0), gorilla/websocket (BSD-2-Clause), golang.org/x (BSD-3-Clause).
