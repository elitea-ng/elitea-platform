class Signer:
    def sign(self, payload: bytes) -> bytes:
        return payload


def make_signer() -> Signer:
    return Signer()


def run_dynamic(rows: dict[str, list[str]], buf: str) -> None:
    rows["k"].append("v")
    sig = make_signer().sign(buf.encode("utf-8"))
    _ = sig.decode("ascii")
