#!/usr/bin/env python3
"""Exercise local backups and verified live mTLS rotation with an extracted DEB."""

import os
import runpy
import socket
import ssl
import subprocess
import sys
import urllib.request
from pathlib import Path

lab = runpy.run_path(str(Path(__file__).with_name("readiness-lab.py")))
run = lab["run"]


def certificates(cli):
    def openssl(*args):
        run("openssl", *args, stderr=subprocess.DEVNULL)

    openssl("req", "-x509", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1",
            "-nodes", "-days", "90", "-subj", "/CN=lab", "-keyout", "ca.key", "-out", "ca.crt",
            "-addext", "keyUsage=critical,keyCertSign,cRLSign")
    Path("ext").write_text("subjectAltName=DNS:localhost\nextendedKeyUsage=serverAuth,clientAuth\n")
    for name in ("first", "second", "user"):
        openssl("req", "-new", "-newkey", "ec", "-pkeyopt", "ec_paramgen_curve:prime256v1",
                "-nodes", "-subj", "/CN=localhost", "-keyout", name+".key", "-out", name+".csr")
        openssl("x509", "-req", "-in", name+".csr", "-CA", "ca.crt", "-CAkey", "ca.key",
                "-CAcreateserial", "-days", "20", "-extfile", "ext", "-out", name+".crt")
        if name != "user":
            run(cli, "request", "security", "certificate", "import", name+".crt", name+".key",
                "ca.crt", "localhost", name+".pem")
            output = run(cli, "show", "security", "certificates", name+".pem", "detail")
            assert "expires within 30 days" in output and "PRIVATE KEY" not in output


def metrics():
    try:
        with urllib.request.urlopen("http://127.0.0.1:9090/metrics", timeout=2) as response:
            return response.read().decode()
    except OSError:
        return ""


def main(root):
    lock = lab["isolate"]()
    nodes = lab["fabric"]()
    vpp = lab["start_vpp"]()
    frr = lab["start_frr"]()
    lab["prepare"]()
    assert lock >= 0 and nodes and frr and vpp.poll() is None
    cli = root / "usr/bin/arca"
    certificates(cli)
    os.replace("first.pem", "active.pem")
    failed = "arca_router_grpc_certificate_reload_failed "
    daemon = lab["start_router"](
        root, "--grpc-listen=127.0.0.1:18443", "--grpc-tls-cert=active.pem",
        "--grpc-tls-key=active.pem", "--grpc-client-ca=ca.crt", "--grpc-client-role=localhost=admin",
        "--grpc-server-ca=ca.crt", "--grpc-server-name=localhost", ready=lambda: failed+"0" in metrics(),
    )
    ctx = ssl.create_default_context(cafile="ca.crt")
    ctx.load_cert_chain("user.crt", "user.key")
    ctx.set_alpn_protocols(["h2"])

    def identity():
        with (
            socket.create_connection(("127.0.0.1", 18443), timeout=3) as sock,
            ctx.wrap_socket(sock, server_hostname="localhost") as tls,
        ):
            return tls.getpeercert(binary_form=True)

    remote = [cli, "--grpc-address=127.0.0.1:18443", "--grpc-server-name=localhost",
              "--grpc-ca=ca.crt", "--grpc-client-cert=user.crt", "--grpc-client-key=user.key"]
    Path("backups").mkdir(mode=0o700)
    listing = ["show", "system", "configuration", "backups", "backups"]
    ids = [run(*remote, "backup", "configuration", "managed", "backups", "retain", "2") for _ in range(3)]
    assert run(cli, *listing).splitlines() == ids[:0:-1]
    assert "valid" in run(cli, *listing, "verify", ids[-1])
    assert not run(*remote, *listing, "diff", ids[-1])
    print("PASS retention, verification and diff")
    session = run(*remote, input="configure\nset system host-name pending\nrun show configuration\nshow\n"
                  f"restore configuration managed backups {ids[-1]}\ncommit check\ndiscard-changes\n")
    assert 0 <= session.find("set system host-name readiness") < session.find("set system host-name pending")
    assert "candidate replaced" in session and "configuration check succeeds" in session
    print("PASS run show configuration, candidate restore and commit check")
    assert identity() == ssl.PEM_cert_to_DER_cert(Path("first.crt").read_text())
    Path("bad.pem").write_text("bad")
    Path("bad.pem").chmod(0o600)
    os.replace("bad.pem", "active.pem")
    lab["wait"](lambda: failed+"1" in metrics(), "reject invalid bundle", daemon)
    assert identity() == ssl.PEM_cert_to_DER_cert(Path("first.crt").read_text())
    os.replace("second.pem", "active.pem")
    lab["wait"](lambda: failed+"0" in metrics(), "rotate server identity", daemon)
    assert identity() == ssl.PEM_cert_to_DER_cert(Path("second.crt").read_text())
    assert "readiness" in run(*remote, "show", "configuration")
    assert daemon.poll() is None
    print("PASS live mTLS rotation, last good identity, reload metrics and gRPC")


if __name__ == "__main__":
    try:
        main(Path(sys.argv[1]).resolve())
    except RuntimeError:
        if Path.cwd() == Path("/run/lab") and Path("router.log").exists():
            print(Path("router.log").read_text().splitlines()[-1], file=sys.stderr)
        raise
