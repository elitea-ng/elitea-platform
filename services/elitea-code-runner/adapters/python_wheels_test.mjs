import { materializeWheels, wheelSource } from "./python_wheels.mjs";

const digest =
  "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824";
const wheel = () => ({
  file_name: "https://files.pythonhosted.org/packages/demo-1-py3-none-any.whl",
  sha256: digest,
});

Deno.test("wheel sources reject alternate authority and unsafe filenames", () => {
  for (
    const url of [
      "http://files.pythonhosted.org/packages/a.whl",
      "https://example.com/a.whl",
      "https://files.pythonhosted.org:444/a.whl",
      "https://user@files.pythonhosted.org/a.whl",
      "https://files.pythonhosted.org/a.whl?token=x",
      "https://files.pythonhosted.org/%2e%2e.whl",
      "https://files.pythonhosted.org/a.zip",
    ]
  ) {
    let rejected = false;
    try {
      wheelSource({ ...wheel(), file_name: url });
    } catch {
      rejected = true;
    }
    if (!rejected) throw new Error(`Unexpected wheel source admitted: ${url}`);
  }
});

Deno.test("cached wheels are reused offline and tampering is rejected", async () => {
  const directory = await Deno.makeTempDir();
  try {
    const path = `${directory}/demo-1-py3-none-any.whl`;
    await Deno.writeTextFile(path, "hello");
    const lock = { packages: { demo: wheel() } };
    await materializeWheels(lock, directory);
    if (lock.packages.demo.file_name !== "demo-1-py3-none-any.whl") {
      throw new Error("Wheel path was not normalized");
    }
    const localLock = { packages: { demo: { ...wheel(), file_name: path } } };
    await materializeWheels(localLock, directory);
    if (localLock.packages.demo.file_name !== "demo-1-py3-none-any.whl") {
      throw new Error("Build-time path leaked into the portable lock");
    }
    await Deno.writeTextFile(path, "changed");
    let rejected = false;
    try {
      await materializeWheels({ packages: { demo: wheel() } }, directory);
    } catch (error) {
      rejected = String(error).includes("digest does not match");
    }
    if (!rejected) throw new Error("Tampered cache was accepted");
  } finally {
    await Deno.remove(directory, { recursive: true });
  }
});

// #3666: in mirror mode a frozen wheel comes from the PyPI mirror's host
// only; PyPI's own file host and any other host are refused.
Deno.test("a wheel URL outside the mirror host is refused in mirror mode", () => {
  const mirror = ["pypi.mirror.example"];
  const admitted = wheelSource(
    {
      ...wheel(),
      file_name:
        "https://pypi.mirror.example/packages/demo-1-py3-none-any.whl",
    },
    mirror,
  );
  if (admitted.url.hostname !== "pypi.mirror.example") {
    throw new Error("The mirror wheel was not admitted");
  }
  for (
    const url of [
      "https://files.pythonhosted.org/packages/demo-1-py3-none-any.whl",
      "https://other.mirror.example/packages/demo-1-py3-none-any.whl",
      "https://pypi.mirror.example.attacker.example/demo-1-py3-none-any.whl",
      "https://pypi.mirror.example:8443/demo-1-py3-none-any.whl",
      "http://pypi.mirror.example/demo-1-py3-none-any.whl",
    ]
  ) {
    let rejected = false;
    try {
      wheelSource({ ...wheel(), file_name: url }, mirror);
    } catch {
      rejected = true;
    }
    if (!rejected) throw new Error(`Wheel outside the mirror admitted: ${url}`);
  }
  // An HTML simple index names the digest in the fragment: only the locked
  // digest is accepted there.
  const fragment = (hash) => ({
    ...wheel(),
    file_name:
      `https://pypi.mirror.example/packages/demo-1-py3-none-any.whl#${hash}`,
  });
  wheelSource(fragment(`sha256=${wheel().sha256}`), mirror);
  for (const hash of [`sha256=${"0".repeat(64)}`, "md5=00", "egg=demo"]) {
    let refused = false;
    try {
      wheelSource(fragment(hash), mirror);
    } catch {
      refused = true;
    }
    if (!refused) throw new Error(`Wheel fragment admitted: ${hash}`);
  }
  // The default stays PyPI's file host; the mirror host is not admitted.
  let rejected = false;
  try {
    wheelSource({
      ...wheel(),
      file_name: "https://pypi.mirror.example/demo-1-py3-none-any.whl",
    });
  } catch {
    rejected = true;
  }
  if (!rejected) throw new Error("A mirror wheel was admitted without mirror mode");
});

Deno.test("materialization refuses a frozen wheel outside the mirror before any download", async () => {
  const directory = await Deno.makeTempDir();
  try {
    let rejected = false;
    try {
      // PyPI's own host, with the mirror's host the only one admitted: no
      // cached file exists, so an admitted URL would be fetched.
      await materializeWheels(
        { packages: { demo: wheel() } },
        directory,
        ["pypi.mirror.example"],
      );
    } catch (error) {
      rejected = String(error).includes("requires a PyPI source");
    }
    if (!rejected) throw new Error("A wheel outside the mirror was materialized");
  } finally {
    await Deno.remove(directory, { recursive: true });
  }
});
