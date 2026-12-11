pub struct Part {
    pub name: &'static str,
    pub bytes: [u8; 32],
}

pub struct Container {
    pub parts: Box<[Part]>,
}

pub fn deserialize_opt(s: &str) -> Result<Option<Part>, ()> {
    let _ = Option::<String>::default();
    let _ = (1..=10)
        .contains(&s.len())
        .then(|| s);
    let _ = s.as_bytes()[1..]
        .iter()
        .enumerate()
        .filter(|(i, _)| *i > 0)
        .all(|_| true);
    let _ = [1u8, 2u8].iter().all(|_| true);
    Ok(None)
}

pub fn iter_parts(items: impl IntoIterator<Item = Part>) -> Result<(&'static str, &'static str), ()> {
    let _ = items.into_iter().count();
    Ok(("a", "b"))
}

impl Container {
    pub fn first_len(&self) -> usize {
        self.parts.len()
    }
}
