// STFix layer-2 peel (v25) for one-sided character PS (UV = TEXCOORD13.xy). Depth-only pass into the layer-2 depth:
// keeps only semi fragments (trmap R > 0) that are BEHIND the front layer (fake depth FD). With depth func greater
// the nearest of them wins = the 2nd semi layer (e.g. the tail behind the semi skirt).
Texture2D<float4> trmap : register(t69);
Texture2D<float4> FD : register(t106);
Texture1D<float4> IniParams : register(t120);

void main(float4 v0 : SV_Position0, float4 v1 : COLOR0, float4 v2 : TEXCOORD0, float4 v3 : TEXCOORD1,
          float4 v4 : TEXCOORD2, float4 v5 : TEXCOORD3, float4 v6 : TEXCOORD4, float4 v7 : TEXCOORD5,
          float4 v8 : TEXCOORD6, float4 v9 : TEXCOORD12, float4 v10 : TEXCOORD13, float4 v11 : TEXCOORD14,
          float4 v12 : TEXCOORD15, out float4 o0 : SV_Target0)
{
    float fd = FD.Load(int3(v0.xy, 0)).x;
    // v27: also skip the twin sheet of a double-sided model (back-to-back copy ~1 mm behind, Layla dress median 0.9 mm,
    // 99% < 9 mm). Reversed-Z: view depth ratio z2/z1 = fd/d2, so 'closer than x165 (relative)' = d2 > fd / (1 + x165).
    float th = IniParams[165].x;
    if (v0.z >= fd / (1 + th) - 0.0000005) discard;
    float2 uv = v10.xy;
    uint w, h; trmap.GetDimensions(w, h);
    float r = trmap.Load(int3(int2(frac(uv) * float2(w, h)), 0)).x;
    if (r <= 0.002) discard;                      // only semi surfaces (opaque ones are drawn by the game itself)
    o0 = 1;
}
