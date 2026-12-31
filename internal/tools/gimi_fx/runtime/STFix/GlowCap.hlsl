// GlowFX capture PS for character main PS (one- and two-sided; UV = TEXCOORD13, back faces .zw).
// Writes diffuse colour * trmap G (0..1) for the light-independent glow. v8: two-sided shaders + per-part intensity handled.
Texture2D<float4> dif : register(t100);
Texture2D<float4> trmap : register(t101);
Texture1D<float4> IniParams : register(t120);
cbuffer cb0 : register(b0) { float4 cb0[512]; }

void main(float4 v0 : SV_Position0, float4 v1 : COLOR0, float4 v2 : TEXCOORD0, float4 v3 : TEXCOORD1,
          float4 v4 : TEXCOORD2, float4 v5 : TEXCOORD3, float4 v6 : TEXCOORD4, float4 v7 : TEXCOORD5,
          float4 v8 : TEXCOORD6, float4 v9 : TEXCOORD12, float4 v10 : TEXCOORD13, float4 v11 : TEXCOORD14,
          float4 v12 : TEXCOORD15, uint ff : SV_IsFrontFace0, out float4 o0 : SV_Target0)
{
    // two-sided character PS: back faces use the second UV when cb0[N].w is set (N = w151)
    bool useB = IniParams[151].z != 0 && ff == 0 && cb0[(uint)IniParams[151].w].w != 0;
    float2 uv0 = useB ? v10.zw : v10.xy;
    float2 uv = frac(uv0);
    uint w, h;
    trmap.GetDimensions(w, h);
    float g = trmap.Load(int3(int2(uv * float2(w, h)), 0)).y * IniParams[152].x;
    dif.GetDimensions(w, h);
    float3 c = dif.Load(int3(int2(uv * float2(w, h)), 0)).rgb;
    o0 = float4(c * g, g > 0.0 ? 1.0 : 0.0);
}
