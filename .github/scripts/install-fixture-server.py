#!/usr/bin/env python3
"""Serves a directory for the installer tests, over https or http.

Some requests redirect instead of serving a file:
  /to/<scheme>/<port>/<path>  302 to <scheme>://localhost:<port>/<path>
  /rel/<path>                 302 to /<path>, a relative Location
  <path>, when <path>.location exists in DIR: 302 to that file's contents

Usage: install-fixture-server.py DIR PORT [CERT KEY]
With CERT and KEY (PEM files) it serves https; without, http.
"""

import functools
import http.server
import os
import ssl
import sys


class Handler(http.server.SimpleHTTPRequestHandler):
    def redirect(self):
        if self.path.startswith("/to/"):
            _, _, scheme, port, rest = self.path.split("/", 4)
            location = f"{scheme}://localhost:{port}/{rest}"
        elif self.path.startswith("/rel/"):
            location = self.path[len("/rel"):]
        elif os.path.isfile(self.translate_path(self.path) + ".location"):
            with open(self.translate_path(self.path) + ".location") as f:
                location = f.read().strip()
        else:
            return False
        self.send_response(302)
        self.send_header("Location", location)
        self.send_header("Content-Length", "0")
        self.end_headers()
        return True

    def do_GET(self):
        if not self.redirect():
            super().do_GET()

    def do_HEAD(self):
        if not self.redirect():
            super().do_HEAD()


def main():
    directory, port = sys.argv[1], int(sys.argv[2])
    handler = functools.partial(Handler, directory=directory)
    server = http.server.ThreadingHTTPServer(("127.0.0.1", port), handler)
    if len(sys.argv) == 5:
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.load_cert_chain(sys.argv[3], sys.argv[4])
        server.socket = context.wrap_socket(server.socket, server_side=True)
    server.serve_forever()


if __name__ == "__main__":
    main()
