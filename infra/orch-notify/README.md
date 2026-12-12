# orch-notify (docs/68)
자동 수정 이벤트를 Discord DM으로 알린다. `feed.py`는 orch-vm(`/usr/local/lib/aigate/orch-notify-feed`), `poller.py`와 plist는 Mac mini.
- 시험: `python3 -I -m unittest` (이 폴더에서)
- 확인: `~/.openclaw/orch-notify/poller.log`, `state.json`(`last_ok`)
- 중지: `launchctl bootout gui/501/com.homeops.orch-notify`
- 접근 회수: orch-vm `/home/ubuntu/.ssh/authorized_keys`에서 `orch-notify-macmini` 줄 삭제 (백업 `/root/backup-orch-notify/`)
