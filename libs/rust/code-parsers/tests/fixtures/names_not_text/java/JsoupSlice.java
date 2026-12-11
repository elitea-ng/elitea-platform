package sample.jsoup;

import java.util.List;
import java.util.Map;

public class Element {
    private Map<String, List<Element>> children;

    public Element(String tag) {}
    public Element(String tag, int depth) {}

    public Element child(int idx) {
        return this;
    }

    public String attr(String key) {
        return key;
    }

    public String inspect(Object node) {
        return ((Element) node).child(0).attr("href");
    }
}
