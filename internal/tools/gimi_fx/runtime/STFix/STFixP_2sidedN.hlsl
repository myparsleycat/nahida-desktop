// v30: generic two-sided character PS variant. The game's back-face UV switch constant differs per shader
// (cb0[258].w Layla 73fdd5f7, [257] Lauma ae605987, [256] Vodyanitsa 1b970f69) -> index passed in x166 ($\STFix\uvcb).
// STFix layer-2 peel (v25) for two-sided character PS (SV_IsFrontFace, cb0[(uint)IniParams[166].x].w picks TEXCOORD13.xy / .zw).
// See STFixP_1sided.hlsl.
Texture2D<float4> trmap : register(t69);
Texture2D<float4> FD : register(t106);
Texture1D<float4> IniParams : register(t120);
cbuffer cb0 : register(b0) { float4 cb0[306]; }

void main(float4 v0 : SV_Position0, float4 v1 : COLOR0, float4 v2 : TEXCOORD0, float4 v3 : TEXCOORD1,
          float4 v4 : TEXCOORD2, float4 v5 : TEXCOORD3, float4 v6 : TEXCOORD4, float4 v7 : TEXCOORD5,
          float4 v8 : TEXCOORD6, float4 v9 : TEXCOORD12, float4 v10 : TEXCOORD13, float4 v11 : TEXCOORD14,
          float4 v12 : TEXCOORD15, uint ff : SV_IsFrontFace, out float4 o0 : SV_Target0)
{
    float fd = FD.Load(int3(v0.xy, 0)).x;
    // v27: also skip the twin sheet of a double-sided model (back-to-back copy ~1 mm behind, Layla dress median 0.9 mm,
    // 99% < 9 mm). Reversed-Z: view depth ratio z2/z1 = fd/d2, so 'closer than x165 (relative)' = d2 > fd / (1 + x165).
    float th = IniParams[165].x;
    if (v0.z >= fd / (1 + th) - 0.0000005) discard;
    bool useB = (ff == 0) && (cb0[(uint)IniParams[166].x].w != 0);
    float2 uv = useB ? v10.zw : v10.xy;
    uint w, h; trmap.GetDimensions(w, h);
    float r = trmap.Load(int3(int2(frac(uv) * float2(w, h)), 0)).x;
    if (r <= 0.002) discard;
    o0 = 1;
}
