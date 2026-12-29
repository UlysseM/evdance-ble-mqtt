Archiving this, as I'm maintaining the other repo https://github.com/UlysseM/harvestthermal-ha, which has the same behavior, but integrates directly into home assistant.

# evdance-ble-mqtt

A Go BLE-to-MQTT bridge (with Home Assistant auto-discovery) for EVDANCE EV chargers (`com.yccteam.evdance`).

## What is this project, and why does it exist?

I purchased a smart car charger (EV-ACS1605U), and while the charger works well, I was quite annoyed that I had to provide PII to a foreign website before being able to connect to it via Bluetooth. Setting up the Wi-Fi connection is also not great from a privacy perspective, so I started looking for a solution to control my charger without having to create an account.

Enter this project: the Bluetooth protocol was reverse-engineered (using the Android APK and Gemini Neon), allowing a server with a Bluetooth dongle to read basic sensors and send commands locally. It is wrapped in MQTT with Home Assistant auto-discovery to make it extra easy to use.

## Disclaimer & Security Note

> **Unofficial project**: This project is independent and not affiliated with or endorsed by EVDANCE / YCCTeam. It interacts with high-current EV charging hardware via a reverse-engineered protocol and is provided as-is under the [MIT License](LICENSE)—use at your own risk.

- **No BLE authentication / PIN is not needed**: The charger's PIN is only used by the official app to bind the device to EVDANCE's cloud API—it is never sent or verified over Bluetooth. Because the charger advertises its `device_id` in plaintext and accepts unauthenticated BLE connections with no pairing, **anyone within Bluetooth range who knows this protocol can read sensors and modify the charger's state or settings** (including starting/stopping charging, changing current limits, or toggling anti-theft mode).
- **Single-connection behavior**: Keeping `evdance-ble-mqtt` continuously connected occupies the charger's single BLE peripheral slot, which stops the charger from advertising to other nearby Bluetooth devices while the bridge is connected.

## Project Structure

```text
evdance-ble-mqtt/
├── app/
│   ├── main.go             # Application entrypoint (MQTT bridge)
│   ├── config/             # YAML config loading & validation
│   ├── evdance/            # BLE protocol library, docs & SVG diagrams
│   │   ├── README.md       # BLE protocol documentation
│   │   ├── frame_format.svg
│   │   ├── handshake_flow.svg
│   │   └── *.go
│   └── mqtt/               # MQTT bridge & Home Assistant discovery
├── docker/
│   ├── Dockerfile          # Multi-stage image build (compiles ./app)
│   └── docker-compose.yml  # Host-network + BlueZ D-Bus compose setup
├── config.example.yaml
├── LICENSE
├── go.mod
└── go.sum
```

For details on the reverse-engineered BLE framing, message types, and DP keys, see [`app/evdance/README.md`](app/evdance/README.md).

## Prerequisites

On the Linux host physically within BLE range of the charger:

- Working Bluetooth Low Energy adapter managed by BlueZ (`bluetoothd` running)
- Adapter powered on (verify with `bluetoothctl show`)
- MQTT broker (e.g., Mosquitto) reachable from the host
- Docker (and Docker Compose, optional) if running containerized

## Configuration

Copy [`config.example.yaml`](config.example.yaml) to `config.yaml` and edit it for your charger and MQTT broker:

```yaml
charger:
  device_id: EVDANCE0000000000000
  addr: AA:BB:CC:DD:EE:FF # optional BLE MAC address fallback
mqtt:
  base_topic: evdance2mqtt
  server: mqtt://192.168.1.10:1883
  client_id: evdance-mqtt
  user: evdance
  password: some-password
homeassistant:
  enabled: true
  discovery_prefix: homeassistant # optional
```

### Fields & Defaults

- `charger.device_id` (required unless `charger.addr` is set): Advertised BLE device name of the charger (used both for scanning and for the `0x0D` BLE handshake; no PIN is required over BLE).
- `charger.addr` (optional): BLE MAC address fallback (useful if `LocalName()` is omitted in scan results).
- `charger.user_id` (optional): User ID string sent during the `0x0D` handshake.
- `charger.scan_timeout_sec` (optional, default `15`): BLE scan timeout in seconds.
- `mqtt.server` (required): Plaintext broker URL or host (`mqtt://` or `tcp://`); omitted scheme/port defaults to `mqtt://` and port `1883`.
- `mqtt.base_topic` (optional, default `evdance`): Root MQTT topic prefix.
- `mqtt.client_id` (optional, default `evdance-mqtt`): MQTT client ID.
- `mqtt.user`, `mqtt.password` (optional): MQTT broker credentials.
- `homeassistant.enabled` (optional, default `false`): When `true`, publishes retained Home Assistant MQTT discovery payloads on connect.
- `homeassistant.discovery_prefix` (optional, default `homeassistant`): Discovery topic prefix.

By default, running `evdance-ble-mqtt` reads the YAML config from `/config`. Two CLI flags are supported:

- `-config /path/to/config.yaml` (default: `/config`): Path to the YAML configuration file.
- `-verbose` (default: `false`): Log raw BLE frames, JSON payloads, and ACKs.

## Running with Docker Compose (Recommended)

Use the prebuilt multi-arch image (`linux/amd64`, `linux/arm64`) published to GitHub Container Registry from [`UlysseM/evdance-ble-mqtt`](https://github.com/UlysseM/evdance-ble-mqtt).

1. Create a `config.yaml` file using the [Configuration](#configuration) example above.
2. Create a `docker-compose.yml` file in the same directory:

```yaml
services:
  evdance-ble-mqtt:
    image: ghcr.io/ulyssem/evdance-ble-mqtt:latest
    container_name: evdance-ble-mqtt
    restart: unless-stopped
    network_mode: host
    security_opt:
      - apparmor:unconfined
    cap_add:
      - NET_ADMIN
      - NET_RAW
    volumes:
      - ./config.yaml:/config:ro
      - /var/run/dbus:/var/run/dbus
    # Uncomment for verbose BLE frame, JSON payload, and ACK logs:
    # command: ["-verbose"]
```

3. Start the container and follow the logs:

```sh
docker compose up -d
docker compose logs -f
```

To build locally from source instead of pulling the GHCR image:

```sh
docker compose -f docker/docker-compose.yml up -d --build
docker compose -f docker/docker-compose.yml logs -f
```

## Running with `docker build` / `docker run`

Build the image from the repository root:

```sh
docker build -f docker/Dockerfile -t evdance-ble-mqtt:latest .
```

Run the container:

```sh
docker run -d \
  --name evdance-ble-mqtt \
  --restart unless-stopped \
  --network host \
  --security-opt apparmor=unconfined \
  --cap-add NET_ADMIN \
  --cap-add NET_RAW \
  -v "$(pwd)/config.yaml:/config:ro" \
  -v /var/run/dbus:/var/run/dbus \
  evdance-ble-mqtt:latest
```

Append `-verbose` at the end of the `docker run` command if you want detailed BLE packet logs.

> **Why `--network host`, `apparmor:unconfined`, and `/var/run/dbus:/var/run/dbus`?**
> `tinygo.org/x/bluetooth` on Linux communicates with the host's BlueZ daemon over the system D-Bus socket (`/var/run/dbus/system_bus_socket`). Mounting `/var/run/dbus` and using host networking gives the container access to the host BlueZ stack and local MQTT broker addresses (such as `localhost` or LAN IPs), while `apparmor:unconfined` prevents Docker's default AppArmor profile on Ubuntu/Debian from blocking D-Bus calls to the host `dbus-daemon`.

## MQTT Topics

Topics below assume `mqtt.base_topic: evdance` (replace `evdance` with your configured `base_topic`, e.g. `evdance2mqtt`):

| Topic | Direction | Retained | Payload |
| --- | --- | --- | --- |
| `evdance/availability` | Publish | Yes | `online` (once BLE connects and charger metrics arrive) / `offline` |
| `evdance/bridge/availability` | Publish | Yes | `online` while the bridge is connected to MQTT / `offline` (LWT and on shutdown) |
| `evdance/sensor/ble_connected` | Publish | Yes | `true` when the BLE link to the charger is established / `false` when it drops |
| `evdance/sensor/plugged_in` | Publish | Yes | `true` / `false` |
| `evdance/sensor/charging` | Publish | Yes | `true` / `false` |
| `evdance/sensor/temperature` | Publish | Yes | Charger temperature (`°C`) |
| `evdance/sensor/voltage` | Publish | Yes | Voltage (`V`) |
| `evdance/sensor/current` | Publish | Yes | Current (`A`) |
| `evdance/sensor/power` | Publish | Yes | Power (`kW`) |
| `evdance/sensor/energy` | Publish | Yes | Energy delivered since last charge (`Wh`) |
| `evdance/sensor/charge_duration` | Publish | Yes | Time since charge start (`s`) |
| `evdance/sensor/charge_complete` | Publish | Yes | `true` / `false` |
| `evdance/sensor/max_current` | Publish | Yes | Configured current limit (`A`) |
| `evdance/sensor/plug_and_charge` | Publish | Yes | `true` (Plug and Charge: auto-start when plugged) / `false` (Anti-theft charging) |
| `evdance/state` | Publish | Yes | Combined JSON snapshot of all fields |
| `evdance/command/charging` | Subscribe | — | `start` / `on` / `true` / `1` or `stop` / `off` / `false` / `0` |
| `evdance/command/max_current` | Subscribe | — | Integer `6`–`16` (1 A step) |
| `evdance/command/plug_and_charge` | Subscribe | — | `true` / `on` / `1` / `plug_and_charge` or `false` / `off` / `0` / `anti_theft` |

## Home Assistant Auto-Discovery

When `homeassistant.enabled: true`, `evdance-ble-mqtt` publishes retained discovery configs under `<discovery_prefix>/<component>/<device_id>/<object_id>/config` for 13 entities:

- **Binary sensors**: `ble_connected` (connectivity, diagnostic), `plugged_in`, `charging`, `charge_complete`
- **Sensors**: `temperature` (`°C`), `voltage` (`V`), `current` (`A`), `power` (`kW`), `energy` (`Wh`), `charge_duration` (`s`)
- **Switches**: `charging_control` (`start` / `stop`), `plug_and_charge` (`true` = Plug and Charge, `false` = Anti-theft charging)
- **Number**: `max_current` (`6`–`16` A slider, step `1`)

The **Bluetooth Connection** sensor only depends on `bridge/availability`, so it shows *Connected* / *Disconnected* (with history) as the BLE link comes and goes. All other entities require both `bridge/availability` and `availability` to be `online`.

## Building & Testing from Source

Requires Go 1.25+:

```sh
go test -race ./...
go vet ./...
CGO_ENABLED=0 GOOS=linux go build -trimpath -ldflags="-s -w" -o evdance-ble-mqtt ./app
```

## BLE Troubleshooting

- **Scan returns 0 devices or hangs**: Verify `bluetoothctl show` shows `Powered: yes` and `bluetoothctl --timeout 5 scan on` detects devices on the host.
- **Stale BlueZ cache / `le-connection-abort-by-local`**: `evdance-ble-mqtt` automatically removes the stale BlueZ cache entry on connect aborts and power-cycles the BLE adapter after 3 consecutive connect failures. You can also trigger this manually on the host with `bluetoothctl remove <MAC>` or `bluetoothctl power off && sleep 1 && bluetoothctl power on`.
- **D-Bus AppArmor / permission denied in Docker**: Ensure `/var/run/dbus` is mounted, `security_opt: [apparmor:unconfined]` is set, and `NET_ADMIN` / `NET_RAW` capabilities are granted.
