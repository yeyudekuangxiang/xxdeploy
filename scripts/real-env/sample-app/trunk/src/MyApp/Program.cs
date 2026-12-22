// xxdeploy 真实环境演练用的示例 ASP.NET Core 应用
var builder = WebApplication.CreateBuilder(args);
var app = builder.Build();

const string AppVersion = "1.0.0";
var startedAt = DateTimeOffset.Now;

app.UseDefaultFiles();
app.UseStaticFiles();

app.MapGet("/health", () => Results.Text("ok"));
app.MapGet("/api/info", (IConfiguration config) => Results.Json(new
{
    version = AppVersion,
    customer = config["Customer"] ?? "(not configured)",
    machine = Environment.MachineName,
    startedAt,
}));

app.Logger.LogInformation("MyApp {Version} starting", AppVersion);
app.Run();
