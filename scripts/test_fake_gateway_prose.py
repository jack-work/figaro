import http.client
import json
import os
import socket
import subprocess
import sys
import tempfile
import time
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
GATEWAY = os.path.join(HERE, "fake-gateway-prose.py")


def free_port():
    s = socket.socket()
    s.bind(("127.0.0.1", 0))
    port = s.getsockname()[1]
    s.close()
    return port


class ChunkedBodyTest(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.TemporaryDirectory()
        self.record = os.path.join(self.dir.name, "requests.jsonl")
        self.replies = os.path.join(self.dir.name, "replies")
        os.makedirs(self.replies)
        self.port = free_port()
        self.proc = subprocess.Popen(
            [sys.executable, GATEWAY, str(self.port), self.record, self.replies],
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )
        for _ in range(100):
            try:
                socket.create_connection(("127.0.0.1", self.port), timeout=0.2).close()
                return
            except OSError:
                time.sleep(0.05)
        self.fail("the gateway never listened")

    def tearDown(self):
        self.proc.terminate()
        self.proc.wait()
        self.dir.cleanup()

    def post(self, body, chunked):
        conn = http.client.HTTPConnection("127.0.0.1", self.port, timeout=10)
        payload = json.dumps(body).encode()
        if chunked:
            parts = [payload[i:i + 7] for i in range(0, len(payload), 7)]
            conn.request("POST", "/v1/chat/completions", body=iter(parts), headers={"Transfer-Encoding": "chunked"}, encode_chunked=True)
        else:
            conn.request("POST", "/v1/chat/completions", body=payload)
        conn.getresponse().read()
        conn.close()

    def recorded(self):
        with open(self.record) as fh:
            return [json.loads(line) for line in fh]

    def test_a_chunked_request_body_is_read_in_full(self):
        body = {"messages": [{"role": "user", "content": "x" * 300 + " the end"}]}
        self.post(body, chunked=True)
        self.assertEqual(self.recorded()[0]["body"], body)

    def test_a_sized_request_body_is_still_read_in_full(self):
        body = {"messages": [{"role": "user", "content": "sized"}]}
        self.post(body, chunked=False)
        self.assertEqual(self.recorded()[0]["body"], body)


if __name__ == "__main__":
    unittest.main()
