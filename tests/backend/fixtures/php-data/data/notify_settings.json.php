<?php http_response_code(404); exit; ?>
{
    "global": [],
    "types": {
        "box_offline": {
            "enabled": true,
            "level": "timeSensitive",
            "offline_after_s": 900,
            "repeat_hours": 6
        },
        "nas_web": {
            "enabled": 1,
            "recovery": 0
        },
        "login_success": {
            "enabled": "1",
            "who": "admin"
        },
        "weekly_report": {
            "enabled": false,
            "weekday": 5,
            "hour": 7
        },
        "mute_changed": {
            "enabled": "0"
        },
        "box_restart": {
            "enabled": true,
            "scope": "all",
            "level": "laut"
        },
        "alte_art": {
            "enabled": true
        }
    }
}