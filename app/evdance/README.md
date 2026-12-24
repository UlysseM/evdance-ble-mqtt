# EVDANCE BLE Protocol

This package implements the reverse-engineered proprietary Bluetooth Low Energy protocol used by EVDANCE smart EV chargers (`com.yccteam.evdance`).

## GATT Service & Characteristic

| Item | UUID | Properties |
| --- | --- | --- |
| Primary Service | `000000ff-0000-1000-8000-00805f9b34fb` | Vendor-specific |
| Data Characteristic | `0000ff01-0000-1000-8000-00805f9b34fb` | Notify & WriteWithoutResponse |

All frames (both RX notifications and TX commands) are exchanged over `0000ff01-0000-1000-8000-00805f9b34fb`. Because BLE notifications can fragment frames across multiple chunks, `FrameAccumulator` buffers bytes until matching `0x7E` delimiters are received.

## Frame Format

![EVDANCE BLE Wire Frame Format](frame_format.svg)

Every packet uses `0x7E` start/end delimiters, `0x7D` byte-stuffing, and a trailing **CRC-8/ITU** checksum (`poly=0x07`, `init=0x00`, `xorout=0x55`, no reflection) computed over the unescaped header and payload bytes (`body`):

| Byte(s) | Field | Description |
| --- | --- | --- |
| `0` | Start | Fixed `0x7E` frame delimiter |
| `body[0]` | `MsgType` | Message type (see table below) |
| `body[1..2]` | `Length` | Big-endian 16-bit length of `SubType + Payload` |
| `body[3]` | `SubType` | Message subtype (e.g. `0x6C` on `0xFC` property JSON, `0x02` on `0x10` auth result) |
| `body[4..]` | `Payload` | Message-specific payload bytes |
| last of inner | `CRC-8/ITU` | Checksum over `body[0..len-1]` |
| last | End | Fixed `0x7E` frame delimiter |

### Byte-Stuffing Rules

Applied after CRC calculation to everything between the `0x7E` delimiters:

- `0x7D` → `0x7D 0x01`
- `0x7E` → `0x7D 0x02`

## Handshake, Telemetry & Control Flow

![EVDANCE BLE Handshake and Telemetry Sequence](handshake_flow.svg)

## Message Types

| `MsgType` | Name | Direction | Description |
| --- | --- | --- | --- |
| `0x02` | `ConnectStatus` | RX | Connection/Wi-Fi status update (client replies with `0xFA` ACK) |
| `0x06` | `DPCommand` | TX | Control command containing a DP tuple (`dpKey`, `dpLen`, `dpValue`) |
| `0x07` | `DPReport` | RX | Incremental Data Point update from charger |
| `0x0D` | `AuthResp` | TX | Handshake reply: `[0x0E] "YCC" [len(deviceName)] deviceName [len(userID)] userID` |
| `0x0E` | `AuthReq` | RX | Authentication request sent by charger shortly after GATT connect |
| `0x10` | `AuthResult` | RX | Auth outcome (`SubType=0x02`, `Payload[0]=0x01` means success) |
| `0xFA` | `ACK` | RX / TX | Acknowledgment (`[0x00, ackedMsgType, 0x00]`) |
| `0xFB` | `DeviceInfoJSON` | RX | Device metadata packet (2 raw bytes in app handler) |
| `0xFC` | `PropertyJSON1` | RX | Full charger telemetry snapshot as JSON (typically `SubType=0x6C` `'l'`) |
| `0xFE` | `PropertyJSON2` | RX | Partial/delta charger telemetry JSON |

## Data Point (DP) Keys (`0x06` / `0x07`)

Each DP payload is encoded as `[dpKey (2 B BE)] [dpLen (2 B BE)] [dpValue (dpLen B)]`:

| `dpKey` | Name | Length | Values / Meaning |
| --- | --- | --- | --- |
| `0x04` | `DPMaxCurrent` | 2 B BE | Charging current limit in Amps (`6`–`16` A) |
| `0x06` | `DPThreePhase` | 6 B | 3 × `uint16` BE: voltage, current, power |
| `0x0E` | `DPWorkingMode` | 1 B | `0x01` = Plug and Charge, `0x02` = Anti-theft, `0x03` = Swipe card |
| `0x11` | `DPDelay` | 4 B BE | Target energy limit (`setKwh`) |
| `0x12` | `DPChargingSwitch` | 1 B | `0x02` = Start charging, `0x01` = Stop charging |

## Telemetry JSON Fields (`0xFC` / `0xFE`)

Example `0xFC` payload (`SubType=0x6C`):

```json
{"voltage":242,"current":15,"status":3,"temper":32,"kw":3585,"kwh":43,"mtp":1,"hour":0,"minute":10,"setcurrent":16,"setKwh":0}
```

| Field | Unit / Type | Notes |
| --- | --- | --- |
| `voltage` | V | Line voltage |
| `current` | A | Active charging current |
| `kw` | **W** (not kW!) | Live power in Watts (`evdance` divides by `1000` for `PowerKW`) |
| `kwh` | **Wh** (not kWh!) | Current/last session energy in Wh (resets when next session starts; no lifetime counter is exposed over BLE) |
| `temper` | °C | Charger temperature |
| `hour`, `minute`, `second` | int | Elapsed session duration (or timer countdown when `Time_state > 0`); `second` is optional |
| `setcurrent` | A | Configured max current limit |
| `setKwh` | int | Target energy limit (`0` = unlimited) |
| `mtp` / `workingMode` | int | `1` = Plug and Charge, `2` = Anti-theft, `3` = Swipe card |
| `status` | int | Physical EV/charger state (see table below) |
| `Time_state` | int (optional) | `0` = none, `1` = delayed start, `2` = delayed stop, `3` = scheduled window, `4` = scheduled plan |
| `chargingType` | int (optional) | Charging mode indicator |
| `exceptionInfo` | string (optional) | Fault detail string |

### Status Codes

| Code | Name | Plugged | Charging | Complete |
| --- | --- | :---: | :---: | :---: |
| `0`, `1` | `waiting_connect_ev` | No | No | No |
| `2` | `wait_charge` | Yes | No | No |
| `3` | `charging` | Yes | Yes | No |
| `4`, `20` | `charging_complete` | Yes | No | Yes |
| `5`–`19`, `21`–`23` | Fault codes (e.g. over-temp, over/under-volt, overcurrent, leakage, not earthed) | *kept* | No | No |

## Hardware & Protocol Notes

- **PIN is cloud-only, not used over BLE**: The charger PIN is only sent to the EVDANCE HTTP cloud API (`/c/pile/bind`) when binding a charger in the official app. Over BLE, the `0x0D` handshake only sends the advertised `deviceName` and an optional `userID` (empty string works).
- **No RTC / clock sync over BLE**: Wall-clock time synchronization and time-of-day schedules are cloud/Wi-Fi only in the official app.
- **No lifetime energy register over BLE**: `kwh` reports only the current/last session Wh and persists while idle until a new session begins.
- **Physical delay button**: Some firmware builds do not emit `Time_state` (or any extra packet) when the physical delay-charging button on the charger is pressed.
