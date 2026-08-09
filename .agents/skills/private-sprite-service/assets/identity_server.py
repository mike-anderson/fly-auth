#!/usr/bin/env python3
import html
import json
import os
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer


class Handler(BaseHTTPRequestHandler):
    def do_GET(self):
        payload = {
            "email": self.headers.get("X-Auth-User-Email", ""),
            "user_id": self.headers.get("X-Auth-User-Id", ""),
            "user_name": self.headers.get("X-Auth-User-Name", ""),
            "method": self.command,
            "path": self.path,
        }
        if "text/html" in self.headers.get("Accept", ""):
            rows = "".join(
                f"<tr><th>{html.escape(key)}</th><td>{html.escape(value)}</td></tr>"
                for key, value in payload.items()
            )
            body = (
                "<!doctype html><html lang=en><meta charset=utf-8>"
                "<meta name=viewport content='width=device-width,initial-scale=1'>"
                "<title>Private Sprite diagnostic</title>"
                "<style>body{font:16px system-ui;max-width:50rem;margin:10vh auto}"
                "th,td{padding:.5rem;text-align:left;border-bottom:1px solid #ddd}</style>"
                "<h1>Private Sprite diagnostic</h1><table>"
                f"{rows}</table></html>"
            ).encode()
            content_type = "text/html; charset=utf-8"
        else:
            body = (json.dumps(payload, sort_keys=True) + "\n").encode()
            content_type = "application/json"

        self.send_response(200)
        self.send_header("Content-Type", content_type)
        self.send_header("Content-Length", str(len(body)))
        self.send_header("Cache-Control", "no-store")
        self.send_header("X-Content-Type-Options", "nosniff")
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, format, *args):
        print("%s - %s" % (self.address_string(), format % args), flush=True)


if __name__ == "__main__":
    port = int(os.environ.get("PORT", "8080"))
    ThreadingHTTPServer(("0.0.0.0", port), Handler).serve_forever()

