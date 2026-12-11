using System;
using System.Collections.Generic;
using static Sample.Analyzers.CSharpCodeFixVerifier<
    Sample.Analyzers.NamespaceMigrationAnalyzer,
    Sample.Analyzers.NamespaceMigrationCodeFixProvider>;

namespace Sample.Humanizer {
    public class Item {
        public string? Name { get; set; }
    }

    public class OtherSvc {
        public void Run() {}
    }

    public class Catalog {
        public IReadOnlyList<Item> Accepted => Array.Empty<Item>();
    }

    public sealed class Holder {
        private readonly (string Label, int H, int M)[] _table = Array.Empty<(string Label, int H, int M)>();
        private global::Google.Protobuf.MessageParser<Item>? _parser;
        public object? Words { get; set; }

        public static Catalog CreateCatalog() => new Catalog();

        public void Process(object raw) {
            ImmutableArray<Item>.Builder b = ImmutableArray.CreateBuilder<Item>();
            ImmutableDictionary<string, Item>.Empty.ToString();
            CreateCatalog().Accepted.ToString();
            ((OtherSvc)raw).Run();
            var t = raw.GetType().ToString();
            var len = _table.Length;
            _ = _parser;
        }
    }
}
