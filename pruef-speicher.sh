#!/bin/bash
# Prüft „Speicher vergrößern“ an einem Schleifenlaufwerk: 2-GB-Abbild (Boot + System) auf einer 8-GB-„Karte“, im Betrieb
# vergrößern, danach Inhalt (Prüfsummen) und Dateisystem prüfen. Braucht root (Bau-Pipeline: sudo).
set -euo pipefail
T=$(mktemp -d); L=""
auf() { umount "$T/m" 2>/dev/null || true; [ -n "$L" ] && losetup -d "$L" || true; rm -rf "$T"; }
trap auf EXIT
truncate -s 8G "$T/karte.img"
printf 'label: dos\nstart=16384, size=524288, type=c\nstart=540672, size=3653632, type=83\n' | sfdisk -q "$T/karte.img"
L=$(losetup -Pf --show "$T/karte.img"); udevadm settle || true
mkfs.ext4 -q "${L}p2"; mkdir "$T/m"; mount "${L}p2" "$T/m"
head -c 300M /dev/urandom > "$T/m/daten"; vorher=$(sha256sum < "$T/m/daten"); id=$(sfdisk --disk-id "$L")
# Beim Vergrößern läuft ein Schreiber weiter — wie am Gerät im Betrieb
( for i in $(seq 1 200); do echo "$i" >> "$T/m/laufend"; sleep 0.02; done ) & W=$!
SPEICHER_PRUEF_MOUNT="$T/m" "$1" -test.run TestVergroessernEcht -test.v
wait $W
sync; echo 3 > /proc/sys/vm/drop_caches
[ "$(sha256sum < "$T/m/daten")" = "$vorher" ] || { echo "Inhalt verändert"; exit 1; }
[ "$(wc -l < "$T/m/laufend")" = 200 ] || { echo "laufendes Schreiben gestört"; exit 1; }
[ "$(sfdisk --disk-id "$L")" = "$id" ] || { echo "Kennung der Karte verändert (Gerät fände seine Systempartition nicht)"; exit 1; }
df -h "$T/m"; umount "$T/m"; e2fsck -fn "${L}p2"
echo "Speicher vergrößern: OK"
