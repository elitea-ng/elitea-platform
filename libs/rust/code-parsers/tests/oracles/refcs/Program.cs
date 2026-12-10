using System;
using System.Collections.Generic;
using System.IO;
using System.Linq;
using System.Reflection;
using Microsoft.CodeAnalysis;
using Microsoft.CodeAnalysis.CSharp;
using Microsoft.CodeAnalysis.CSharp.Syntax;

if (args.Length < 2)
{
    Console.Error.WriteLine("Usage: RefCs <cs_corpus_root> <out_tsv>");
    return 1;
}

var root = Path.GetFullPath(args[0]);
var outTsv = Path.GetFullPath(args[1]);
var files = Directory.GetFiles(root, "*.cs", SearchOption.AllDirectories)
    .Where(p => !p.Contains($"{Path.DirectorySeparatorChar}obj{Path.DirectorySeparatorChar}")
             && !p.Contains($"{Path.DirectorySeparatorChar}bin{Path.DirectorySeparatorChar}"))
    .OrderBy(p => p, StringComparer.Ordinal)
    .ToList();

var trees = new List<SyntaxTree>();
var treeToRel = new Dictionary<string, string>(StringComparer.Ordinal);
var parseOpts = CSharpParseOptions.Default.WithLanguageVersion(LanguageVersion.Preview);

foreach (var file in files)
{
    var rel = Path.GetRelativePath(root, file).Replace(Path.DirectorySeparatorChar, '/');
    var src = File.ReadAllText(file);
    var tree = CSharpSyntaxTree.ParseText(src, parseOpts, path: rel);
    trees.Add(tree);
    treeToRel[rel] = rel;
}

var refs = new List<MetadataReference>();
var seenAssemblies = new HashSet<string>(StringComparer.OrdinalIgnoreCase);
var trusted = AppContext.GetData("TRUSTED_PLATFORM_ASSEMBLIES") as string ?? "";
foreach (var dll in trusted.Split(Path.PathSeparator, StringSplitOptions.RemoveEmptyEntries))
{
    if (seenAssemblies.Add(Path.GetFileNameWithoutExtension(dll)) && File.Exists(dll))
    {
        refs.Add(MetadataReference.CreateFromFile(dll));
    }
}

var compilation = CSharpCompilation.Create(
    "CorpusOracle",
    trees,
    refs,
    new CSharpCompilationOptions(OutputKind.DynamicallyLinkedLibrary));

static string TypeChain(ISymbol sym)
{
    var parts = new List<string>();
    var cur = sym.ContainingType;
    while (cur != null)
    {
        parts.Add(cur.Name);
        cur = cur.ContainingType;
    }
    parts.Reverse();
    return string.Join(".", parts);
}

static string QualifiedSymbol(ISymbol sym)
{
    if (sym is IMethodSymbol ms)
    {
        var prefix = TypeChain(ms);
        var name = ms.MethodKind == MethodKind.Constructor ? (ms.ContainingType?.Name ?? ".ctor") : ms.Name;
        return string.IsNullOrEmpty(prefix) ? name : $"{prefix}.{name}";
    }
    if (sym is INamedTypeSymbol ts)
    {
        var prefix = TypeChain(ts);
        return string.IsNullOrEmpty(prefix) ? ts.Name : $"{prefix}.{ts.Name}";
    }
    var p = TypeChain(sym);
    return string.IsNullOrEmpty(p) ? sym.Name : $"{p}.{sym.Name}";
}

static string EnclosingSourceSymbol(SemanticModel model, SyntaxNode node)
{
    for (var cur = node.Parent; cur != null; cur = cur.Parent)
    {
        if (cur is MethodDeclarationSyntax or ConstructorDeclarationSyntax or PropertyDeclarationSyntax or LocalFunctionStatementSyntax)
        {
            var declared = model.GetDeclaredSymbol(cur);
            if (declared != null)
                return QualifiedSymbol(declared);
        }
        if (cur is BaseTypeDeclarationSyntax bt)
        {
            var declared = model.GetDeclaredSymbol(bt);
            if (declared != null)
                return QualifiedSymbol(declared);
        }
    }
    return "<module>";
}

var rows = new SortedSet<string>(StringComparer.Ordinal);
foreach (var tree in trees)
{
    var model = compilation.GetSemanticModel(tree);
    var srcPath = tree.FilePath;
    var rootNode = tree.GetRoot();
    foreach (var node in rootNode.DescendantNodes())
    {
        string relation;
        if (node is InvocationExpressionSyntax or ConstructorInitializerSyntax)
            relation = "calls";
        else if (node is ObjectCreationExpressionSyntax or ImplicitObjectCreationExpressionSyntax)
            relation = "creates";
        else
            continue;

        var info = model.GetSymbolInfo(node);
        var targetSym = info.Symbol ?? info.CandidateSymbols.FirstOrDefault();
        if (targetSym == null)
            continue;

        var loc = targetSym.Locations.FirstOrDefault(l => l.IsInSource && l.SourceTree != null && treeToRel.ContainsKey(l.SourceTree.FilePath));
        if (loc == null)
            continue;

        var targetPath = loc.SourceTree!.FilePath;
        var srcSym = EnclosingSourceSymbol(model, node);
        var targetName = QualifiedSymbol(targetSym);
        if (relation == "creates" && targetSym is IMethodSymbol ctor && ctor.ContainingType != null)
            targetName = QualifiedSymbol(ctor.ContainingType);

        var line = node.GetLocation().GetLineSpan().StartLinePosition.Line + 1;
        rows.Add($"csharp\t{srcPath}\t{srcSym}\t{relation}\t{targetPath}\t{targetName}\t{line}\troslyn_semantic");
    }
}

Directory.CreateDirectory(Path.GetDirectoryName(outTsv)!);
using var writer = new StreamWriter(outTsv, false);
writer.WriteLine("language\tsource_path\tsource_symbol\trelation\ttarget_path\ttarget_symbol\tline\trule");
foreach (var r in rows)
    writer.WriteLine(r);

Console.WriteLine($"Roslyn RefCs extracted {rows.Count} intra-corpus edges across {files.Count} files.");

if (args.Length >= 4 && args[2] == "--multi")
{
    var multiOut = Path.GetFullPath(args[3]);
    var multiRows = new SortedSet<string>(StringComparer.Ordinal);

    void CollectNamedTypes(ITypeSymbol? ty, ICollection<INamedTypeSymbol> acc, int depth)
    {
        if (ty == null || depth > 6) return;
        if (ty is IArrayTypeSymbol arr)
        {
            CollectNamedTypes(arr.ElementType, acc, depth + 1);
            return;
        }
        if (ty is INamedTypeSymbol nt)
        {
            if (nt.Locations.Any(l => l.IsInSource && l.SourceTree != null && treeToRel.ContainsKey(l.SourceTree.FilePath)))
            {
                acc.Add(nt.OriginalDefinition);
            }
            foreach (var ta in nt.TypeArguments)
            {
                CollectNamedTypes(ta, acc, depth + 1);
            }
        }
    }

    foreach (var tree in trees)
    {
        var model = compilation.GetSemanticModel(tree);
        var srcPath = tree.FilePath;
        var rootNode = tree.GetRoot();
        foreach (var td in rootNode.DescendantNodes().OfType<TypeDeclarationSyntax>())
        {
            if (model.GetDeclaredSymbol(td) is not INamedTypeSymbol sym) continue;
            var srcSym = QualifiedSymbol(sym);
            var line = td.GetLocation().GetLineSpan().StartLinePosition.Line + 1;

            if (sym.BaseType != null)
            {
                var loc = sym.BaseType.OriginalDefinition.Locations.FirstOrDefault(
                    l => l.IsInSource && l.SourceTree != null && treeToRel.ContainsKey(l.SourceTree.FilePath));
                if (loc != null)
                {
                    multiRows.Add($"csharp\t{srcPath}\t{srcSym}\textends\t{loc.SourceTree!.FilePath}\t{QualifiedSymbol(sym.BaseType.OriginalDefinition)}\t{line}\troslyn_basetype");
                }
            }
            foreach (var iface in sym.Interfaces)
            {
                var loc = iface.OriginalDefinition.Locations.FirstOrDefault(
                    l => l.IsInSource && l.SourceTree != null && treeToRel.ContainsKey(l.SourceTree.FilePath));
                if (loc != null)
                {
                    multiRows.Add($"csharp\t{srcPath}\t{srcSym}\textends\t{loc.SourceTree!.FilePath}\t{QualifiedSymbol(iface.OriginalDefinition)}\t{line}\troslyn_interface");
                }
            }
            foreach (var member in sym.GetMembers())
            {
                var mLine = member.Locations.FirstOrDefault()?.GetLineSpan().StartLinePosition.Line + 1 ?? line;
                var typeRefs = new List<INamedTypeSymbol>();
                string? mSrc = null;
                if (member is IFieldSymbol fs && !fs.IsImplicitlyDeclared)
                {
                    CollectNamedTypes(fs.Type, typeRefs, 0);
                    mSrc = srcSym;
                }
                else if (member is IPropertySymbol ps)
                {
                    CollectNamedTypes(ps.Type, typeRefs, 0);
                    mSrc = srcSym;
                }
                else if (member is IMethodSymbol ms && ms.MethodKind is MethodKind.Ordinary or MethodKind.Constructor)
                {
                    CollectNamedTypes(ms.ReturnType, typeRefs, 0);
                    foreach (var p in ms.Parameters) CollectNamedTypes(p.Type, typeRefs, 0);
                    mSrc = QualifiedSymbol(ms);
                }
                if (mSrc == null) continue;
                foreach (var targetTy in typeRefs)
                {
                    var tloc = targetTy.Locations.FirstOrDefault(
                        l => l.IsInSource && l.SourceTree != null && treeToRel.ContainsKey(l.SourceTree.FilePath));
                    if (tloc == null) continue;
                    var tgtName = QualifiedSymbol(targetTy);
                    if (tgtName == srcSym && mSrc == srcSym) continue;
                    multiRows.Add($"csharp\t{srcPath}\t{mSrc}\tuses_type\t{tloc.SourceTree!.FilePath}\t{tgtName}\t{mLine}\troslyn_member_or_sig_type");
                }
            }
        }
    }

    Directory.CreateDirectory(Path.GetDirectoryName(multiOut)!);
    using var mWriter = new StreamWriter(multiOut, false);
    mWriter.WriteLine("language\tsource_path\tsource_symbol\trelation\ttarget_path\ttarget_symbol\tline\trule");
    foreach (var r in multiRows)
        mWriter.WriteLine(r);
    Console.WriteLine($"Roslyn RefCs extracted {multiRows.Count} multi-relation (extends + uses_type) edges.");
}
return 0;
