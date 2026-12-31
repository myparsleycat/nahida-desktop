// GlowFX add pass: adds the captured glow (diffuse * trmap G) to the lit HDR scene, light-independent.
// Only where the captured surface is still the visible one (its depth == final scene depth).
Texture2D<float4> GC : register(t100);   // glow colour (0..1), a = 1 where G > 0
Texture2D<float4> GD : register(t101);   // depth of the glow parts (captured with the game's own depth state)
Texture2D<float4> SD : register(t102);   // final scene depth (the deferred lighting's depth input)
Texture1D<float4> IniParams : register(t120);

#ifdef VERTEX_SHADER
void main(uint id : SV_VertexID, out float4 pos : SV_Position0)
{
    float2 uv = float2((id << 1) & 2, id & 2);
    pos = float4(uv * float2(2, -2) + float2(-1, 1), 0, 1);
}
#endif

#ifdef PIXEL_SHADER
void main(float4 pos : SV_Position0, out float4 o0 : SV_Target0)
{
    int2 q = int2(pos.xy);
    float4 c = GC.Load(int3(q, 0));
    bool hit = max(c.r, max(c.g, c.b)) > 0.0;   // v5: alpha is not written by the capture (game write mask) -> use rgb
    if (!hit) discard;
    float d = GD.Load(int3(q, 0)).x;
    float s = SD.Load(int3(q, 0)).x;
    if (abs(d - s) > 1e-6 + 1e-4 * abs(s)) discard;   // covered by something drawn later
    o0 = float4(c.rgb * IniParams[150].x, 0);
}
#endif
